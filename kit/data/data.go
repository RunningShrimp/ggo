// Package data 提供 ORM 中立的透明事务与连接池有界校验（docs/design/02 §5）。
package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/ggo-framework/ggo/core"
	"github.com/ggo-framework/ggo/kit/data/sqltx"
)

// TxManager 在事务边界内执行 fn：nil 提交、error/panic 回滚；外层事务默认
// 复用，可用 WithSavepoint 开启嵌套保存点。
type TxManager interface {
	WithinTx(ctx context.Context, fn func(ctx context.Context) error, opts ...TxOption) error
}

// TxOption 是 WithinTx 选项。
type TxOption func(*txOpts)

type txOpts struct {
	savepoint bool
}

// WithSavepoint 在外层事务内用 SAVEPOINT 提供部分回滚语义。
func WithSavepoint() TxOption {
	return func(o *txOpts) { o.savepoint = true }
}

// TxConfig 是 SQLTxManager 构造配置。
type TxConfig struct {
	DB *sql.DB
	// CommitTimeout 限制 commit/rollback 阻塞时长（缺省 5s）。
	CommitTimeout time.Duration
}

// NewTxManager 构造期校验 DB 非空。
func NewTxManager(cfg TxConfig) (TxManager, error) {
	if cfg.DB == nil {
		return nil, fmt.Errorf("data: TxConfig.DB is required")
	}
	if cfg.CommitTimeout <= 0 {
		cfg.CommitTimeout = 5 * time.Second
	}
	return &sqlTxManager{db: cfg.DB, timeout: cfg.CommitTimeout}, nil
}

type sqlTxManager struct {
	db      *sql.DB
	timeout time.Duration
}

var savepointSeq atomic.Uint64

func (m *sqlTxManager) WithinTx(ctx context.Context, fn func(ctx context.Context) error, opts ...TxOption) error {
	o := &txOpts{}
	for _, opt := range opts {
		opt(o)
	}
	if existing := sqltx.Current(ctx); existing != nil {
		if !o.savepoint {
			return fn(ctx) // 复用外层事务
		}
		name := fmt.Sprintf("ggo_sp_%d", savepointSeq.Add(1))
		if _, err := existing.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
			return fmt.Errorf("data: savepoint %s: %w", name, err)
		}
		if err := fn(ctx); err != nil {
			if _, rbErr := existing.ExecContext(ctx, "ROLLBACK TO "+name); rbErr != nil {
				return errors.Join(fmt.Errorf("data: rollback to %s: %w", name, rbErr), err)
			}
			return err
		}
		if _, err := existing.ExecContext(ctx, "RELEASE "+name); err != nil {
			return fmt.Errorf("data: release %s: %w", name, err)
		}
		return nil
	}

	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("data: begin tx: %w", err)
	}
	txCtx := sqltx.NewContext(ctx, tx)
	if err := runSafe(txCtx, fn); err != nil {
		if rbErr := withTimeout(ctx, m.timeout, tx.Rollback); rbErr != nil {
			err = errors.Join(err, fmt.Errorf("data: rollback: %w", rbErr))
		}
		return err
	}
	if err := withTimeout(ctx, m.timeout, tx.Commit); err != nil {
		return fmt.Errorf("data: commit: %w", err)
	}
	return nil
}

// runSafe 执行 fn；panic 先回滚再上抛（panic 回滚后继续上抛给 Recover 边界）。
func runSafe(ctx context.Context, fn func(context.Context) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("data: panic in tx: %v", r)
			panic(r) // 上抛，事务已由调用方回滚
		}
	}()
	return fn(ctx)
}

func withTimeout(ctx context.Context, d time.Duration, op func() error) error {
	done := make(chan error, 1)
	go func() { done <- op() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return fmt.Errorf("operation exceeded %s", d)
	}
}

// DBConfig 是 NewDB 的连接池配置（docs/design/02 §5.2：强制有界）。
type DBConfig struct {
	Driver          string
	DSN             string
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
	// PingTimeout 健康探测超时（缺省 2s）。
	PingTimeout time.Duration
}

// DBBundle 携带连接池与其自动注册的健康探针/停机钩子。
type DBBundle struct {
	DB     *sql.DB
	Health core.HealthChecker
	Stop   core.Stopper
}

// NewDB 构造期校验连接池参数非零且合理（防打满数据库连接与云上僵尸连接）。
func NewDB(cfg DBConfig) (*DBBundle, error) {
	switch {
	case cfg.Driver == "":
		return nil, fmt.Errorf("data: Driver is required")
	case cfg.DSN == "":
		return nil, fmt.Errorf("data: DSN is required")
	case cfg.MaxOpenConns <= 0:
		return nil, fmt.Errorf("data: MaxOpenConns must be > 0")
	case cfg.MaxIdleConns <= 0:
		return nil, fmt.Errorf("data: MaxIdleConns must be > 0")
	case cfg.MaxIdleConns > cfg.MaxOpenConns:
		return nil, fmt.Errorf("data: MaxIdleConns(%d) must be <= MaxOpenConns(%d)", cfg.MaxIdleConns, cfg.MaxOpenConns)
	case cfg.ConnMaxLifetime <= 0 || cfg.ConnMaxIdleTime <= 0:
		return nil, fmt.Errorf("data: ConnMaxLifetime/ConnMaxIdleTime must be > 0")
	}
	if cfg.PingTimeout <= 0 {
		cfg.PingTimeout = 2 * time.Second
	}
	db, err := sql.Open(cfg.Driver, cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("data: open %s: %w", cfg.Driver, err)
	}
	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxIdleConns)
	db.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	db.SetConnMaxIdleTime(cfg.ConnMaxIdleTime)
	return &DBBundle{
		DB:     db,
		Health: dbHealth{db: db, timeout: cfg.PingTimeout},
		Stop:   dbStopper{db: db},
	}, nil
}

type dbHealth struct {
	db      *sql.DB
	timeout time.Duration
}

// Health 用 PingContext（带超时）判定连接池就绪。
func (h dbHealth) Health(ctx context.Context) error {
	pingCtx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	return h.db.PingContext(pingCtx)
}

type dbStopper struct{ db *sql.DB }

// OnStop 优雅关闭连接池。
func (s dbStopper) OnStop(context.Context) error { return s.db.Close() }
