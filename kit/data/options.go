package data

import (
	"database/sql"
	"time"
)

// TxManagerOption 定制 TxConfig。
type TxManagerOption func(*TxConfig)

// WithDB 设置事务管理器持有的连接池。
func WithDB(db *sql.DB) TxManagerOption { return func(c *TxConfig) { c.DB = db } }

// WithCommitTimeout 限制 commit/rollback 阻塞时长。
func WithCommitTimeout(d time.Duration) TxManagerOption {
	return func(c *TxConfig) { c.CommitTimeout = d }
}

// DBOption 定制 DBConfig。
type DBOption func(*DBConfig)

// WithDriver 设置驱动名。
func WithDriver(name string) DBOption { return func(c *DBConfig) { c.Driver = name } }

// WithDSN 设置数据源。
func WithDSN(dsn string) DBOption { return func(c *DBConfig) { c.DSN = dsn } }

// WithMaxOpenConns 设置最大打开连接数。
func WithMaxOpenConns(n int) DBOption { return func(c *DBConfig) { c.MaxOpenConns = n } }

// WithMaxIdleConns 设置最大空闲连接数。
func WithMaxIdleConns(n int) DBOption { return func(c *DBConfig) { c.MaxIdleConns = n } }

// WithConnMaxLifetime 设置连接最大存活时长。
func WithConnMaxLifetime(d time.Duration) DBOption {
	return func(c *DBConfig) { c.ConnMaxLifetime = d }
}

// WithConnMaxIdleTime 设置连接最大空闲时长。
func WithConnMaxIdleTime(d time.Duration) DBOption {
	return func(c *DBConfig) { c.ConnMaxIdleTime = d }
}

// WithPingTimeout 设置健康探测超时。
func WithPingTimeout(d time.Duration) DBOption { return func(c *DBConfig) { c.PingTimeout = d } }
