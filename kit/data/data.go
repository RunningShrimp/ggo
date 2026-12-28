// Package data provides spi.TxManager and a bounded host-managed *DB.
package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
)

type TxManagerOption func(*sqlTxManager) error

func WithDB(db *sql.DB) TxManagerOption {
	return contract.CheckedOption(db != nil, "data: nil db", func(m *sqlTxManager) { m.db = db })
}
func WithCommitTimeout(d time.Duration) TxManagerOption {
	return contract.CheckedOption(d > 0, "data: timeout <= 0", func(m *sqlTxManager) { m.timeout = d })
}
func NewTxManager(opts ...TxManagerOption) (spi.TxManager, error) {
	m := &sqlTxManager{timeout: 5 * time.Second}
	if err := contract.ApplyOptions(m, opts, "data: nil option"); err != nil {
		return nil, err
	}
	if m.db == nil {
		return nil, errors.New("data: DB required")
	}
	return m, nil
}

type sqlTxManager struct {
	db      *sql.DB
	timeout time.Duration
	spSeq   atomic.Uint64
}

var _ spi.TxManager = (*sqlTxManager)(nil)

func (m *sqlTxManager) WithinTx(ctx context.Context, fn func(context.Context) error, opts ...spi.TxOption) error {
	if ctx == nil {
		return errors.New("data: nil context")
	}
	var o spi.TxOptions
	if err := contract.ApplyOptions(&o, opts, "data: nil TxOption"); err != nil {
		return err
	}
	if cur := sqltx.Current(ctx); cur != nil {
		if sqltx.Executor(ctx, m.db) != cur {
			return errors.New("data: cross-pool nested tx")
		}
		if !o.Savepoint {
			return fn(ctx)
		}
		sp := fmt.Sprintf("ggo_sp_%d", m.spSeq.Add(1))
		if _, err := cur.ExecContext(ctx, "SAVEPOINT "+sp); err != nil {
			return fmt.Errorf("data: savepoint: %w", err)
		}
		return m.guard(ctx, func(c context.Context) error {
			if _, e := cur.ExecContext(c, "ROLLBACK TO SAVEPOINT "+sp); e != nil {
				return e
			}
			_, e := cur.ExecContext(c, "RELEASE SAVEPOINT "+sp)
			return e
		},
			func() error { _, e := cur.ExecContext(ctx, "RELEASE SAVEPOINT "+sp); return e },
			func() error { return fn(ctx) })
	}
	tx, err := m.db.BeginTx(ctx, &sql.TxOptions{Isolation: o.Isolation, ReadOnly: o.ReadOnly})
	if err != nil {
		return fmt.Errorf("data: begin: %w", err)
	}
	return m.guard(ctx, func(context.Context) error { return tx.Rollback() },
		func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return tx.Commit()
		},
		func() error { return fn(sqltx.WithTx(ctx, m.db, tx)) })
}

func (m *sqlTxManager) guard(ctx context.Context, rb func(context.Context) error, commit, fn func() error) error {
	defer func() {
		if r := recover(); r != nil {
			_ = m.rollbackTx(ctx, rb)
			panic(r)
		}
	}()
	if err := fn(); err != nil {
		canceled := ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
		if rerr := m.rollbackTx(ctx, rb); rerr != nil && !(canceled && errors.Is(rerr, sql.ErrTxDone)) {
			return errors.Join(err, fmt.Errorf("data: rollback: %w", rerr))
		}
		return err
	}
	if err := commit(); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			_ = m.rollbackTx(ctx, rb)
		}
		return fmt.Errorf("data: commit: %w", err)
	}
	return nil
}

func (m *sqlTxManager) rollbackTx(ctx context.Context, op func(context.Context) error) error {
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.timeout)
	defer cancel()
	return op(rbCtx)
}

type DBOption func(*dbCfg) error
type dbCfg struct {
	name, driver, dsn              string
	maxOpen, maxIdle               int
	maxLifetime, maxIdleTime, ping time.Duration
}

func WithDBName(v string) DBOption {
	return contract.CheckedOption(v != "", "data: empty name", func(c *dbCfg) { c.name = v })
}
func WithDriver(v string) DBOption {
	return contract.CheckedOption(v != "", "data: empty driver", func(c *dbCfg) { c.driver = v })
}
func WithDSN(v string) DBOption {
	return contract.CheckedOption(v != "", "data: empty dsn", func(c *dbCfg) { c.dsn = v })
}
func WithMaxOpenConns(n int) DBOption {
	return contract.CheckedOption(n > 0, "data: maxOpen <= 0", func(c *dbCfg) { c.maxOpen = n })
}
func WithMaxIdleConns(n int) DBOption {
	return contract.CheckedOption(n > 0, "data: maxIdle <= 0", func(c *dbCfg) { c.maxIdle = n })
}
func WithConnMaxLifetime(d time.Duration) DBOption {
	return contract.CheckedOption(d > 0, "data: lifetime <= 0", func(c *dbCfg) { c.maxLifetime = d })
}
func WithConnMaxIdleTime(d time.Duration) DBOption {
	return contract.CheckedOption(d > 0, "data: idleTime <= 0", func(c *dbCfg) { c.maxIdleTime = d })
}
func WithPingTimeout(d time.Duration) DBOption {
	return contract.CheckedOption(d > 0, "data: pingTimeout <= 0", func(c *dbCfg) { c.ping = d })
}

type DB struct {
	name        string
	db          *sql.DB
	pingTimeout time.Duration
}

var (
	_ host.Component     = (*DB)(nil)
	_ host.Starter       = (*DB)(nil)
	_ host.Stopper       = (*DB)(nil)
	_ host.HealthChecker = (*DB)(nil)
)

func NewDB(ctx context.Context, opts ...DBOption) (*DB, error) {
	c := dbCfg{name: "db", ping: 2 * time.Second}
	if err := contract.ApplyOptions(&c, opts, "data: nil option"); err != nil {
		return nil, err
	}
	if ctx == nil || c.driver == "" || c.dsn == "" || c.maxOpen <= 0 || c.maxIdle <= 0 || c.maxIdle > c.maxOpen || c.maxLifetime <= 0 || c.maxIdleTime <= 0 {
		return nil, errors.New("data: invalid DB config")
	}
	db, err := sql.Open(c.driver, c.dsn)
	if err != nil {
		return nil, fmt.Errorf("data: open: %w", err)
	}
	db.SetMaxOpenConns(c.maxOpen)
	db.SetMaxIdleConns(c.maxIdle)
	db.SetConnMaxLifetime(c.maxLifetime)
	db.SetConnMaxIdleTime(c.maxIdleTime)
	d := &DB{c.name, db, c.ping}
	if err := d.Health(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("data: ping %s: %w", c.name, err)
	}
	return d, nil
}
func (d *DB) Name() string                      { return d.name }
func (d *DB) SQL() *sql.DB                      { return d.db }
func (d *DB) OnStart(ctx context.Context) error { return d.Health(ctx) }
func (d *DB) OnStop(context.Context) error      { return d.db.Close() }
func (d *DB) Health(ctx context.Context) error {
	pCtx, cancel := context.WithTimeout(ctx, d.pingTimeout)
	defer cancel()
	return d.db.PingContext(pCtx)
}
