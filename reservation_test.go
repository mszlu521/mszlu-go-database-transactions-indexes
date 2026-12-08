package main

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func openTestDatabase(ctx context.Context, maxOpen int) (*sql.DB, error) {
	db, err := openDatabase(ctx, maxOpen)
	if err != nil {
		return nil, err
	}
	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func TestPoolWaitAndRecovery(t *testing.T) {
	db, err := openTestDatabase(context.Background(), 1)
	if err != nil {
		t.Fatal(publicMessage(err))
	}
	defer db.Close()
	before, err := readAvailable(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	waits := db.Stats().WaitCount
	_, err = poolProbe(ctx, db, false)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want deadline, got %v", err)
	}
	if db.Stats().WaitCount <= waits {
		t.Fatal("没有记录连接池等待")
	}
	value, err := readAvailable(db)
	if err != nil || value != before {
		t.Fatalf("恢复查询: value=%d err=%v", value, err)
	}
	t.Logf("pool wait recovered_available=%d", value)
}

func TestUseTxDoesNotBorrowAgain(t *testing.T) {
	db, err := openTestDatabase(context.Background(), 1)
	if err != nil {
		t.Fatal(publicMessage(err))
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	waits := db.Stats().WaitCount
	if _, err := poolProbe(ctx, db, true); err != nil {
		t.Fatal(err)
	}
	if db.Stats().WaitCount != waits {
		t.Fatal("tx查询不应再借连接")
	}
}

func TestSameRequestReplaysWithoutDebit(t *testing.T) {
	db, err := openTestDatabase(context.Background(), 1)
	if err != nil {
		t.Fatal(publicMessage(err))
	}
	defer db.Close()
	before, err := readAvailable(db)
	if err != nil || before < 1 {
		t.Fatalf("需要101至少有1个名额: %d %v", before, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result, err := reserve(ctx, db, "seed-r1", 101, 1)
	if err != nil || !result.Replayed || result.Reservation.Quantity != 1 {
		t.Fatalf("want original replay, result=%+v err=%v", result, err)
	}
	after, err := readAvailable(db)
	if err != nil || after != before {
		t.Fatalf("重复编号后名额: %d %v", after, err)
	}
}

func TestSameKeyDifferentPayloadConflicts(t *testing.T) {
	db, err := openTestDatabase(context.Background(), 1)
	if err != nil {
		t.Fatal(publicMessage(err))
	}
	defer db.Close()
	before, err := readAvailable(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := reserve(ctx, db, "seed-r1", 101, 2); !errors.Is(err, errRequestConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
	if after, err := readAvailable(db); err != nil || after != before {
		t.Fatalf("conflict changed stock: %d %v", after, err)
	}
}

func TestInsufficientCapacityDoesNotKeepKey(t *testing.T) {
	db, err := openTestDatabase(context.Background(), 1)
	if err != nil {
		t.Fatal(publicMessage(err))
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := reserve(ctx, db, "req-too-many", 101, 6); !errors.Is(err, errNoCapacity) {
		t.Fatalf("want no capacity, got %v", err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM reservations WHERE request_key='req-too-many'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("placeholder remained: count=%d err=%v", count, err)
	}
}

func TestConcurrentSameRequestDebitsOnce(t *testing.T) {
	db, err := openTestDatabase(context.Background(), 2)
	if err != nil {
		t.Fatal(publicMessage(err))
	}
	defer db.Close()
	before, err := readAvailable(db)
	if err != nil || before < 2 {
		t.Fatalf("need at least two seats: %d %v", before, err)
	}
	start := make(chan struct{})
	type outcome struct {
		result ReserveResult
		err    error
	}
	results := make(chan outcome, 2)
	for range 2 {
		go func() {
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			r, e := reserve(ctx, db, "req-concurrent-09", 101, 2)
			results <- outcome{r, e}
		}()
	}
	close(start)
	created, replayed := 0, 0
	for range 2 {
		o := <-results
		if o.err != nil {
			t.Fatal(o.err)
		}
		if o.result.Replayed {
			replayed++
		} else {
			created++
		}
	}
	if created != 1 || replayed != 1 {
		t.Fatalf("created=%d replayed=%d", created, replayed)
	}
	after, err := readAvailable(db)
	if err != nil || after != before-2 {
		t.Fatalf("debit must happen once: %d %v", after, err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM reservations WHERE request_key='req-concurrent-09'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("reservation count=%d err=%v", count, err)
	}
	cleanup, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup.Rollback()
	deleted, err := cleanup.Exec("DELETE FROM reservations WHERE request_key='req-concurrent-09' AND sku_id=101 AND quantity=2")
	if err != nil {
		t.Fatal(err)
	}
	removed, err := deleted.RowsAffected()
	if err != nil || removed != 1 {
		t.Fatalf("cleanup rows=%d err=%v", removed, err)
	}
	if _, err := cleanup.Exec("UPDATE stock SET available=available+2 WHERE sku_id=101"); err != nil {
		t.Fatal(err)
	}
	if err := cleanup.Commit(); err != nil {
		t.Fatal(err)
	}
	if restored, err := readAvailable(db); err != nil || restored != before {
		t.Fatalf("cleanup stock=%d err=%v", restored, err)
	}
}

func TestDeadlineWhileClaimingKeyDoesNotDebit(t *testing.T) {
	db, err := openTestDatabase(context.Background(), 1)
	if err != nil {
		t.Fatal(publicMessage(err))
	}
	defer db.Close()
	blocker, err := openTestDatabase(context.Background(), 1)
	if err != nil {
		t.Fatal(publicMessage(err))
	}
	defer blocker.Close()
	before, err := readAvailable(db)
	if err != nil || before < 1 {
		t.Fatalf("需要101至少有1个名额: %d %v", before, err)
	}
	tx, err := blocker.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var key string
	if err := tx.QueryRow("SELECT request_key FROM reservations WHERE request_key='seed-r1' FOR UPDATE").Scan(&key); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err = reserve(ctx, db, "seed-r1", 101, 1)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), "insert:") {
		t.Fatalf("应在唯一键INSERT等待超时: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	// 取消会触发异步回滚；新查询可能稍等锁释放，但必须在自己的期限内恢复。
	after, err := readAvailable(db)
	if err != nil || after != before {
		t.Fatalf("超时后名额: %d %v", after, err)
	}
	t.Logf("insert deadline recovered_available=%d", after)
}

func TestCanceledBeforeBeginDoesNotWrite(t *testing.T) {
	db, err := openTestDatabase(context.Background(), 1)
	if err != nil {
		t.Fatal(publicMessage(err))
	}
	defer db.Close()
	before, err := readAvailable(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reserve(ctx, db, "req-cancel-check", 101, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled, got %v", err)
	}
	after, err := readAvailable(db)
	if err != nil || after != before {
		t.Fatalf("取消后名额: %d %v", after, err)
	}
}

func TestCommitFailureMessageKeepsUnknownOutcome(t *testing.T) {
	err := &commitUncertain{cause: context.DeadlineExceeded}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("丢失底层错误")
	}
	if !strings.Contains(publicMessage(err), "按原请求编号核对") {
		t.Fatal("不能将未知提交结果当成未提交")
	}
}
