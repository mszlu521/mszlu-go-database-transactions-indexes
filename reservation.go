package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/go-sql-driver/mysql"
)

var errNoCapacity = errors.New("no capacity")
var errRequestConflict = errors.New("request key payload conflict")
var requestKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type Reservation struct {
	Key       string
	SKU       int64
	Quantity  int64
	CreatedAt time.Time
}

type ReserveResult struct {
	Reservation Reservation
	Replayed    bool
}

type commitUncertain struct{ cause error }

func (e *commitUncertain) Error() string { return "commit not confirmed" }
func (e *commitUncertain) Unwrap() error { return e.cause }

func reserve(ctx context.Context, db *sql.DB, key string, sku, quantity int64) (ReserveResult, error) {
	if !requestKeyPattern.MatchString(key) || sku < 1 || quantity < 1 || quantity > 1000 {
		return ReserveResult{}, inputError("key须为1至64位字母、数字、下划线或连字符；sku为正整数，quantity为1至1000")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return ReserveResult{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO reservations
		(request_key,sku_id,quantity) VALUES (?,?,?)`, key, sku, quantity)
	if err != nil {
		var dbErr *mysql.MySQLError
		if !errors.As(err, &dbErr) || dbErr.Number != 1062 {
			return ReserveResult{}, fmt.Errorf("insert: %w", err)
		}
		var existing Reservation
		if readErr := tx.QueryRowContext(ctx, `SELECT request_key,sku_id,quantity,created_at
			FROM reservations WHERE request_key=?`, key).Scan(&existing.Key, &existing.SKU, &existing.Quantity, &existing.CreatedAt); readErr != nil {
			return ReserveResult{}, fmt.Errorf("read-existing: %w", readErr)
		}
		if existing.SKU != sku || existing.Quantity != quantity {
			return ReserveResult{}, errRequestConflict
		}
		return ReserveResult{Reservation: existing, Replayed: true}, nil
	}
	result, err := tx.ExecContext(ctx, `UPDATE stock SET available=available-?
		WHERE sku_id=? AND available>=?`, quantity, sku, quantity)
	if err != nil {
		return ReserveResult{}, fmt.Errorf("debit: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return ReserveResult{}, fmt.Errorf("affected: %w", err)
	}
	if changed != 1 {
		return ReserveResult{}, errNoCapacity
	}
	var createdAt time.Time
	if err := tx.QueryRowContext(ctx, "SELECT created_at FROM reservations WHERE request_key=?", key).Scan(&createdAt); err != nil {
		return ReserveResult{}, fmt.Errorf("read-created-at: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ReserveResult{}, &commitUncertain{cause: err}
	}
	return ReserveResult{Reservation: Reservation{Key: key, SKU: sku, Quantity: quantity, CreatedAt: createdAt}}, nil
}

func poolProbe(ctx context.Context, db *sql.DB, useTx bool) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var available int64
	if useTx {
		err = tx.QueryRowContext(ctx, "SELECT available FROM stock WHERE sku_id=101").Scan(&available)
	} else {
		err = db.QueryRowContext(ctx, "SELECT available FROM stock WHERE sku_id=101").Scan(&available)
	}
	return available, err
}

func readAvailable(db *sql.DB) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var value int64
	err := db.QueryRowContext(ctx, "SELECT available FROM stock WHERE sku_id=101").Scan(&value)
	return value, err
}
