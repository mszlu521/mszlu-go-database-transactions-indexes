package main

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"
)

type legacyReservation struct {
	key      string
	sku      int64
	quantity int64
}

type legacyStock struct {
	sku       int64
	available int64
}

func readLegacyReservations(t *testing.T, db *sql.DB) []legacyReservation {
	t.Helper()
	rows, err := db.Query("SELECT request_key,sku_id,quantity FROM reservations ORDER BY request_key")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []legacyReservation
	for rows.Next() {
		var row legacyReservation
		if err := rows.Scan(&row.key, &row.sku, &row.quantity); err != nil {
			t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func readLegacyStock(t *testing.T, db *sql.DB) []legacyStock {
	t.Helper()
	rows, err := db.Query("SELECT sku_id,available FROM stock ORDER BY sku_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []legacyStock
	for rows.Next() {
		var row legacyStock
		if err := rows.Scan(&row.sku, &row.available); err != nil {
			t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMigrationBackfillsCanResumeAndRejectsDrift(t *testing.T) {
	db, err := openDatabase(context.Background(), 2)
	if err != nil {
		t.Fatal(publicMessage(err))
	}
	defer db.Close()
	reservationsBefore := readLegacyReservations(t, db)
	stockBefore := readLegacyStock(t, db)
	if len(reservationsBefore) < 1 || len(stockBefore) < 1 {
		t.Fatalf("legacy rows: reservations=%d stock=%d", len(reservationsBefore), len(stockBefore))
	}
	// This test can be rerun after the lab has already migrated. On a legacy
	// schema, the first migrate call also checks the real backfill path.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE version=2 AND name='reservation-created-at'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("ledger rows=%d err=%v", count, err)
	}
	reservationsAfter := readLegacyReservations(t, db)
	stockAfter := readLegacyStock(t, db)
	if !reflect.DeepEqual(reservationsAfter, reservationsBefore) || !reflect.DeepEqual(stockAfter, stockBefore) {
		t.Fatalf("migration changed business rows: reservations before=%+v after=%+v stock before=%+v after=%+v", reservationsBefore, reservationsAfter, stockBefore, stockAfter)
	}
	var created time.Time
	if err := db.QueryRow("SELECT created_at FROM reservations WHERE request_key='seed-r1'").Scan(&created); err != nil || created.IsZero() {
		t.Fatalf("backfilled timestamp=%v err=%v", created, err)
	}
	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil || count != 1 {
		t.Fatalf("rerun ledger rows=%d err=%v", count, err)
	}
	// MySQL may commit the ALTER TABLE before the ledger INSERT succeeds.
	// Leaving the column but removing its ledger row reproduces that restart.
	if _, err := db.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version=2"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db); err != nil {
		t.Fatalf("resume after DDL-before-ledger: %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE schema_migrations SET name='wrong-name' WHERE version=2"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db); err == nil || !errors.As(err, new(schemaDriftError)) {
		t.Fatalf("want drift error, got %v", err)
	}
	var rows int
	if err := db.QueryRow("SELECT COUNT(*) FROM reservations").Scan(&rows); err != nil || rows != len(reservationsBefore) {
		t.Fatalf("existing rows lost: %d want %d; %v", rows, len(reservationsBefore), err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE schema_migrations SET name='reservation-created-at' WHERE version=2"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO schema_migrations (version,name) VALUES (3,'future-schema')"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db); err == nil || !errors.As(err, new(schemaDriftError)) {
		t.Fatalf("want future-version drift error, got %v", err)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version=3"); err != nil {
		t.Fatal(err)
	}
}
