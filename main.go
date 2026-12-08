package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"
)

func run() error {
	op := flag.String("op", "reserve", "reserve, migrate, probe-db, probe-tx")
	key := flag.String("key", "", "请求编号")
	sku := flag.Int64("sku", 101, "商品编号")
	quantity := flag.Int64("quantity", 1, "预订数量")
	pool := flag.Int("pool", 1, "连接池上限1至4")
	limit := flag.Duration("timeout", 2*time.Second, "一次操作的总期限")
	flag.Parse()
	if flag.NArg() != 0 || (*op != "reserve" && *op != "migrate" && *op != "probe-db" && *op != "probe-tx") || *limit < 100*time.Millisecond || *limit > 10*time.Second {
		return inputError("op须为reserve、migrate、probe-db或probe-tx，timeout须为100ms至10s，不能带额外参数")
	}
	parent, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	db, err := openDatabase(parent, *pool)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(parent, *limit)
	defer cancel()
	if *op == "migrate" {
		if err := migrate(ctx, db); err != nil {
			return err
		}
		fmt.Printf("schema_version=%d\n", currentSchemaVersion)
		return nil
	}
	if *op == "reserve" {
		if err := requireCurrentSchema(ctx, db); err != nil {
			return err
		}
		result, err := reserve(ctx, db, *key, *sku, *quantity)
		if err != nil {
			return err
		}
		if result.Replayed {
			fmt.Printf("replayed key=%s sku=%d quantity=%d created_at=%s\n", result.Reservation.Key, result.Reservation.SKU, result.Reservation.Quantity, result.Reservation.CreatedAt.UTC().Format(time.RFC3339Nano))
		} else {
			fmt.Printf("reserved key=%s sku=%d quantity=%d created_at=%s\n", result.Reservation.Key, result.Reservation.SKU, result.Reservation.Quantity, result.Reservation.CreatedAt.UTC().Format(time.RFC3339Nano))
		}
		return nil
	}
	before := db.Stats().WaitCount
	value, probeErr := poolProbe(ctx, db, *op == "probe-tx")
	if probeErr != nil {
		fmt.Printf("probe=%s\n", publicMessage(probeErr))
	} else {
		fmt.Printf("probe_available=%d\n", value)
	}
	waitDelta := db.Stats().WaitCount - before
	// 旧ctx可能已经过期，恢复查询使用新的期限。
	recovered, recoveryErr := readAvailable(db)
	if recoveryErr != nil {
		return recoveryErr
	}
	fmt.Printf("wait_count_delta=%d recovered_available=%d\n", waitDelta, recovered)
	return probeErr
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, publicMessage(err))
		os.Exit(1)
	}
}
