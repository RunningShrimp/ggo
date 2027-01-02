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

// TxManagerOption configures a sqlTxManager returned by NewTxManager.
type TxManagerOption func(*sqlTxManager) error

// WithDB sets the *sql.DB connection pool managed by the TxManager.
func WithDB(db *sql.DB) TxManagerOption {
	return contract.CheckedOption(db != nil, "data: nil db", func(m *sqlTxManager) { m.db = db })
}

// WithCommitTimeout sets the detached timeout used for rollback operations.
func WithCommitTimeout(d time.Duration) TxManagerOption {
	return contract.CheckedOption(d > 0, "data: timeout <= 0", func(m *sqlTxManager) { m.timeout = d })
}

// NewTxManager constructs a spi.TxManager backed by database/sql.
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

type txOptsKey struct{}
type txOptsEntry struct {
	db   *sql.DB
	opts spi.TxOptions
	prev *txOptsEntry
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
	if fn == nil {
		return errors.New("data: nil tx func")
	}
	var o spi.TxOptions
	if err := contract.ApplyOptions(&o, opts, "data: nil TxOption"); err != nil {
		return err
	}
	if cur, ok := sqltx.Executor(ctx, m.db).(*sql.Tx); ok && cur != nil {
		if err := checkNestedTxOptions(ctx, m.db, o); err != nil {
			return err
		}
		if !o.Savepoint {
			return fn(ctx)
		}
		sp := fmt.Sprintf("ggo_sp_%d", m.spSeq.Add(1))
		if _, err := cur.ExecContext(ctx, "SAVEPOINT "+sp); err != nil {
			return fmt.Errorf("data: savepoint: %w", err)
		}
		return m.guard(
			ctx,
			func(c context.Context) error {
				if _, e := cur.ExecContext(c, "ROLLBACK TO SAVEPOINT "+sp); e != nil {
					return e
				}
				_, e := cur.ExecContext(c, "RELEASE SAVEPOINT "+sp)
				return e
			},
			func() error {
				_, e := cur.ExecContext(ctx, "RELEASE SAVEPOINT "+sp)
				return e
			},
			func() error { return fn(ctx) },
			true,
		)
	}
	tx, err := m.db.BeginTx(ctx, &sql.TxOptions{Isolation: mapIsolation(o.Isolation), ReadOnly: o.ReadOnly})
	if err != nil {
		return fmt.Errorf("data: begin: %w", err)
	}
	prevOpts, _ := ctx.Value(txOptsKey{}).(*txOptsEntry)
	txCtx := context.WithValue(sqltx.WithTx(ctx, m.db, tx), txOptsKey{}, &txOptsEntry{db: m.db, opts: o, prev: prevOpts})
	return m.guard(
		ctx,
		func(context.Context) error { return tx.Rollback() },
		func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return tx.Commit()
		},
		func() error { return fn(txCtx) },
		false,
	)
}

func mapIsolation(level spi.IsolationLevel) sql.IsolationLevel {
	switch level {
	case spi.IsolationDefault:
		return sql.LevelDefault
	case spi.IsolationReadUncommitted:
		return sql.LevelReadUncommitted
	case spi.IsolationReadCommitted:
		return sql.LevelReadCommitted
	case spi.IsolationWriteCommitted:
		return sql.LevelWriteCommitted
	case spi.IsolationRepeatableRead:
		return sql.LevelRepeatableRead
	case spi.IsolationSnapshot:
		return sql.LevelSnapshot
	case spi.IsolationSerializable:
		return sql.LevelSerializable
	case spi.IsolationLinearizable:
		return sql.LevelLinearizable
	default:
		return sql.LevelDefault
	}
}

func checkNestedTxOptions(ctx context.Context, db *sql.DB, inner spi.TxOptions) error {
	var outer spi.TxOptions
	hasOuter := false
	for e, _ := ctx.Value(txOptsKey{}).(*txOptsEntry); e != nil; e = e.prev {
		if e.db == db {
			outer, hasOuter = e.opts, true
			break
		}
	}
	if !hasOuter {
		if inner.Isolation != spi.IsolationDefault {
			return fmt.Errorf("data: nested tx isolation %s requires matching outer tx", inner.Isolation)
		}
		if inner.ReadOnly {
			return errors.New("data: nested read-only tx requires matching outer tx")
		}
		return nil
	}
	if inner.Isolation != spi.IsolationDefault && inner.Isolation != outer.Isolation {
		return fmt.Errorf(
			"data: nested tx isolation %s incompatible with outer %s",
			inner.Isolation, outer.Isolation,
		)
	}
	if inner.ReadOnly && !outer.ReadOnly {
		return errors.New("data: nested read-only tx incompatible with read-write outer tx")
	}
	return nil
}

func (m *sqlTxManager) guard(
	ctx context.Context, rb func(context.Context) error, commit, fn func() error, rbOnCommitErr bool,
) error {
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
		if rbOnCommitErr || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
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

// DBOption configures a host-managed DB pool.
type DBOption func(*dbCfg) error

type dbCfg struct {
	name, driver, dsn              string
	maxOpen, maxIdle               int
	maxLifetime, maxIdleTime, ping time.Duration
}

// WithDBName sets the component name reported to host.Host.
func WithDBName(v string) DBOption {
	return contract.CheckedOption(v != "", "data: empty name", func(c *dbCfg) { c.name = v })
}

// WithDriver sets the database/sql driver name.
func WithDriver(v string) DBOption {
	return contract.CheckedOption(v != "", "data: empty driver", func(c *dbCfg) { c.driver = v })
}

// WithDSN sets the database/sql data source name.
func WithDSN(v string) DBOption {
	return contract.CheckedOption(v != "", "data: empty dsn", func(c *dbCfg) { c.dsn = v })
}

// WithMaxOpenConns sets the maximum number of open connections (> 0).
func WithMaxOpenConns(n int) DBOption {
	return contract.CheckedOption(n > 0, "data: maxOpen <= 0", func(c *dbCfg) { c.maxOpen = n })
}

// WithMaxIdleConns sets the maximum number of idle connections (>= 0).
func WithMaxIdleConns(n int) DBOption {
	return contract.CheckedOption(n >= 0, "data: maxIdle < 0", func(c *dbCfg) { c.maxIdle = n })
}

// WithConnMaxLifetime sets the maximum lifetime of a pooled connection (> 0).
func WithConnMaxLifetime(d time.Duration) DBOption {
	return contract.CheckedOption(d > 0, "data: lifetime <= 0", func(c *dbCfg) { c.maxLifetime = d })
}

// WithConnMaxIdleTime sets the maximum idle duration for a pooled connection (> 0).
func WithConnMaxIdleTime(d time.Duration) DBOption {
	return contract.CheckedOption(d > 0, "data: idleTime <= 0", func(c *dbCfg) { c.maxIdleTime = d })
}

// WithPingTimeout sets the timeout applied to Health and initial startup ping.
func WithPingTimeout(d time.Duration) DBOption {
	return contract.CheckedOption(d > 0, "data: pingTimeout <= 0", func(c *dbCfg) { c.ping = d })
}

// DB wraps a bounded *sql.DB implementing host lifecycle and health interfaces.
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

// NewDB opens, configures, and pings a bounded *sql.DB pool.
func NewDB(ctx context.Context, opts ...DBOption) (*DB, error) {
	c := dbCfg{name: "db", ping: 2 * time.Second}
	if err := contract.ApplyOptions(&c, opts, "data: nil option"); err != nil {
		return nil, err
	}
	switch {
	case ctx == nil:
		return nil, errors.New("data: nil context")
	case c.driver == "":
		return nil, errors.New("data: driver required")
	case c.dsn == "":
		return nil, errors.New("data: dsn required")
	case c.maxOpen <= 0:
		return nil, errors.New("data: maxOpen must be > 0")
	case c.maxIdle < 0:
		return nil, errors.New("data: maxIdle must be >= 0")
	case c.maxIdle > c.maxOpen:
		return nil, fmt.Errorf("data: maxIdle (%d) exceeds maxOpen (%d)", c.maxIdle, c.maxOpen)
	case c.maxLifetime <= 0:
		return nil, errors.New("data: connMaxLifetime must be > 0")
	case c.maxIdleTime <= 0:
		return nil, errors.New("data: connMaxIdleTime must be > 0")
	}
	db, err := sql.Open(c.driver, c.dsn)
	if err != nil {
		return nil, fmt.Errorf("data: open: %w", err)
	}
	db.SetMaxOpenConns(c.maxOpen)
	db.SetMaxIdleConns(c.maxIdle)
	db.SetConnMaxLifetime(c.maxLifetime)
	db.SetConnMaxIdleTime(c.maxIdleTime)
	d := &DB{name: c.name, db: db, pingTimeout: c.ping}
	if err := d.Health(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("data: ping %s: %w", c.name, err)
	}
	return d, nil
}

// Name returns the configured component name.
func (d *DB) Name() string { return d.name }

// SQL returns the underlying *sql.DB connection pool.
func (d *DB) SQL() *sql.DB { return d.db }

// OnStart verifies database reachability via Health.
func (d *DB) OnStart(ctx context.Context) error { return d.Health(ctx) }

// OnStop closes the underlying *sql.DB connection pool.
func (d *DB) OnStop(context.Context) error { return d.db.Close() }

// Health pings the database within the configured ping timeout.
func (d *DB) Health(ctx context.Context) error {
	if ctx == nil {
		return errors.New("data: nil context")
	}
	pCtx, cancel := context.WithTimeout(ctx, d.pingTimeout)
	defer cancel()
	return d.db.PingContext(pCtx)
}
