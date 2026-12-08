package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/go-sql-driver/mysql"
)

type inputError string

func (e inputError) Error() string { return string(e) }

func openDatabase(ctx context.Context, maxOpen int) (*sql.DB, error) {
	if maxOpen < 1 || maxOpen > 4 {
		return nil, inputError("pool须为1至4")
	}
	user, password := os.Getenv("DB_USER"), os.Getenv("DB_PASSWORD")
	name, addr := os.Getenv("DB_NAME"), os.Getenv("DB_ADDR")
	if name == "" {
		name = "mszlu_tx_lab"
	}
	if addr == "" {
		addr = "127.0.0.1:3306"
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`).MatchString(user) || password == "" {
		return nil, inputError("请设置DB_USER和非空DB_PASSWORD")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`).MatchString(name) {
		return nil, inputError("DB_NAME须为1至64位英文字母、数字或下划线")
	}
	host, port, err := net.SplitHostPort(addr)
	n, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || n < 1 || n > 65535 || (host != "127.0.0.1" && host != "::1") {
		return nil, inputError("DB_ADDR须为本机回环地址与有效端口")
	}
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.DBName = user, password, name
	cfg.Net, cfg.Addr = "tcp", addr
	cfg.ParseTime, cfg.Loc = true, time.UTC
	if err := cfg.Apply(mysql.Charset("utf8mb4", "utf8mb4_0900_ai_ci")); err != nil {
		return nil, fmt.Errorf("charset: %w", err)
	}
	cfg.Params = map[string]string{"time_zone": "'+00:00'"}
	cfg.Timeout = 2 * time.Second
	cfg.ReadTimeout, cfg.WriteTimeout = 3*time.Second, 3*time.Second
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("connector: %w", err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxOpen)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(time.Minute)
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	return db, nil
}

func publicMessage(err error) string {
	var uncertain *commitUncertain
	if errors.As(err, &uncertain) {
		return "提交未得到确认；按原请求编号核对预订，不要换编号重试"
	}
	var invalid inputError
	if errors.As(err, &invalid) {
		return invalid.Error()
	}
	if errors.Is(err, errNoCapacity) {
		return "名额不足或商品不存在，未保存预订"
	}
	if errors.Is(err, errRequestConflict) {
		return "请求编号已用于不同商品或数量；未修改名额"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "操作超时，检查连接占用和锁等待"
	}
	if errors.Is(err, context.Canceled) {
		return "操作已取消"
	}
	var dbErr *mysql.MySQLError
	if errors.As(err, &dbErr) {
		return fmt.Sprintf("数据库返回错误，编号%d", dbErr.Number)
	}
	return "数据库操作失败，请检查配置、服务及表结构"
}
