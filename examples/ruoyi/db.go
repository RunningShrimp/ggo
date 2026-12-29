// Package main 是 gGo 框架的若依（RuoYi-Vue）企业级复刻：
// 系统管理后端（用户/角色/菜单/部门/字典/参数/操作日志 + JWT 登录鉴权）。
//
// 证明点：gGo core+kit 覆盖 RuoYi 后端的核心能力——模块化路由、结构化鉴权、
// 参数绑定校验、分页列表、事务写、异步操作日志、优雅停机、健康探针。
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/RunningShrimp/ggo/kit/data"
)

//go:embed schema.sql
var schemaSQL string

// openDB 打开有界 SQLite 连接池并执行种子 schema（幂等：IF NOT EXISTS/INSERT OR IGNORE）。
func openDB(path string) (*data.DB, error) {
	// 连接池>1 + 异步日志 worker 并发写：SQLite 默认回滚日志下读会撞 SQLITE_BUSY。
	// WAL 让读写不互斥，busy_timeout 等待写-写锁；_txlock=immediate 避免
	// DEFERRED 事务先读后写时撞 SQLITE_BUSY_SNAPSHOT (517)（异步日志队列并发写入时必现）。
	if !strings.Contains(path, "?") {
		path = "file:" + path + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_txlock=immediate"
	}
	bundle, err := data.NewDB(
		context.Background(),
		data.WithDriver("sqlite"),
		data.WithDSN(path),
		data.WithMaxOpenConns(8),
		data.WithMaxIdleConns(4),
		data.WithConnMaxLifetime(30*60*1e9), // 30m
		data.WithConnMaxIdleTime(5*60*1e9),  // 5m
	)
	if err != nil {
		return nil, fmt.Errorf("ruoyi: open db: %w", err)
	}
	if _, err := bundle.SQL().ExecContext(context.Background(), schemaSQL); err != nil {
		_ = bundle.OnStop(context.Background())
		return nil, fmt.Errorf("ruoyi: apply schema: %w", err)
	}
	return bundle, nil
}

// nowSeconds 统一秒级时间戳（RuoYi 表时间列）。
func nowSeconds() int64 { return time.Now().Unix() }

// queryInt64 单值查询辅助。
func queryInt64(ctx context.Context, db *sql.DB, q string, args ...any) (int64, error) {
	var v int64
	err := db.QueryRowContext(ctx, q, args...).Scan(&v)
	return v, err
}
