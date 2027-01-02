// Package pgxdata adapts github.com/jackc/pgx/v5/pgxpool to core/spi.TxManager
// and core/host.Component with same-pool isolation, standard SQL savepoints,
// and panic rollback using context.WithoutCancel.
package pgxdata

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultName          = "pgx"
	rollbackTimeout      = 5 * time.Second
	defaultHealthTimeout = 3 * time.Second
)

// ErrWrongPool is returned when a context carries a transaction from another Manager/pool.
var ErrWrongPool = errors.New("pgxdata: transaction belongs to a different pool")

var (
	_ spi.TxManager      = (*Manager)(nil)
	_ host.Component     = (*Manager)(nil)
	_ host.Starter       = (*Manager)(nil)
	_ host.Stopper       = (*Manager)(nil)
	_ host.HealthChecker = (*Manager)(nil)
)

type pgxTx interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

type poolIface interface {
	Ping(ctx context.Context) error
	Close()
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgxTx, error)
}

type pgxPoolAdapter struct {
	pool *pgxpool.Pool
}

// Ping delegates to pgxpool.Pool.Ping.
func (a pgxPoolAdapter) Ping(ctx context.Context) error { return a.pool.Ping(ctx) }

// Close delegates to pgxpool.Pool.Close.
func (a pgxPoolAdapter) Close() { a.pool.Close() }

// BeginTx delegates to pgxpool.Pool.BeginTx.
func (a pgxPoolAdapter) BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgxTx, error) {
	return a.pool.BeginTx(ctx, txOptions)
}

type txKey struct{}

type txEntry struct {
	owner     *Manager
	tx        pgxTx
	isolation spi.IsolationLevel
	readOnly  bool
}

// Option configures a pgx Manager.
type Option func(*config) error

type config struct {
	name            string
	dsn             string
	maxConns        int32
	minConns        int32
	maxConnLifetime time.Duration
	maxConnIdleTime time.Duration
	poolCfg         *pgxpool.Config
	realPool        *pgxpool.Pool
	pool            poolIface
	poolFactory     func(context.Context) (poolIface, error)
}

// WithName sets the component name reported to host.Host.
func WithName(name string) Option {
	return contract.CheckedOption(name != "", "pgxdata: name must be non-empty", func(c *config) { c.name = name })
}

// WithDSN configures the PostgreSQL connection string used to open a managed pool.
func WithDSN(dsn string) Option {
	return contract.CheckedOption(strings.TrimSpace(dsn) != "", "pgxdata: dsn must be non-empty", func(c *config) {
		c.dsn = dsn
	})
}

// WithMaxConns sets pgxpool.Config.MaxConns (> 0) when opening a pool from WithDSN.
func WithMaxConns(n int32) Option {
	return contract.CheckedOption(n > 0, "pgxdata: maxConns must be positive", func(c *config) { c.maxConns = n })
}

// WithMinConns sets pgxpool.Config.MinConns (>= 0) when opening a pool from WithDSN.
func WithMinConns(n int32) Option {
	return contract.CheckedOption(n >= 0, "pgxdata: minConns must be non-negative", func(c *config) {
		c.minConns = n
	})
}

// WithMaxConnLifetime sets pgxpool.Config.MaxConnLifetime (> 0) when opening a pool from WithDSN.
func WithMaxConnLifetime(d time.Duration) Option {
	return contract.CheckedOption(d > 0, "pgxdata: maxConnLifetime must be positive", func(c *config) {
		c.maxConnLifetime = d
	})
}

// WithMaxConnIdleTime sets pgxpool.Config.MaxConnIdleTime (> 0) when opening a pool from WithDSN.
func WithMaxConnIdleTime(d time.Duration) Option {
	return contract.CheckedOption(d > 0, "pgxdata: maxConnIdleTime must be positive", func(c *config) {
		c.maxConnIdleTime = d
	})
}

// WithPool borrows a caller-managed *pgxpool.Pool. OnStop will not close it.
func WithPool(pool *pgxpool.Pool) Option {
	return contract.CheckedOption(pool != nil, "pgxdata: pool must not be nil", func(c *config) {
		c.realPool = pool
		c.pool = pgxPoolAdapter{pool: pool}
	})
}

func withPool(pool poolIface) Option {
	return contract.CheckedOption(pool != nil, "pgxdata: pool must not be nil", func(c *config) { c.pool = pool })
}

func withPoolFactory(fn func(context.Context) (poolIface, error)) Option {
	return func(c *config) error {
		if fn == nil {
			return errors.New("pgxdata: pool factory must not be nil")
		}
		c.poolFactory = fn
		return nil
	}
}

// Manager implements spi.TxManager and host.Component over pgxpool.
type Manager struct {
	cfg       config
	spSeq     atomic.Uint64
	mu        sync.Mutex
	cond      *sync.Cond
	initing   bool
	realPool  *pgxpool.Pool
	pool      poolIface
	ownedPool bool
	closed    bool
}

// New constructs a validated pgx Manager.
func New(opts ...Option) (*Manager, error) {
	cfg := config{name: defaultName}
	if err := contract.ApplyOptions(&cfg, opts, "pgxdata: nil option"); err != nil {
		return nil, err
	}
	if cfg.pool == nil && cfg.dsn == "" && cfg.poolFactory == nil {
		return nil, errors.New("pgxdata: either pool or dsn is required")
	}
	if cfg.minConns > 0 && cfg.maxConns > 0 && cfg.minConns > cfg.maxConns {
		return nil, fmt.Errorf("pgxdata: minConns (%d) exceeds maxConns (%d)", cfg.minConns, cfg.maxConns)
	}
	if cfg.pool == nil && cfg.poolFactory == nil {
		poolCfg, err := pgxpool.ParseConfig(cfg.dsn)
		if err != nil {
			return nil, fmt.Errorf("pgxdata: parse dsn: %w", err)
		}
		if cfg.maxConns > 0 {
			poolCfg.MaxConns = cfg.maxConns
		}
		if cfg.minConns > 0 {
			poolCfg.MinConns = cfg.minConns
		}
		if cfg.maxConnLifetime > 0 {
			poolCfg.MaxConnLifetime = cfg.maxConnLifetime
		}
		if cfg.maxConnIdleTime > 0 {
			poolCfg.MaxConnIdleTime = cfg.maxConnIdleTime
		}
		cfg.poolCfg = poolCfg
	}
	m := &Manager{cfg: cfg, realPool: cfg.realPool, pool: cfg.pool}
	m.cond = sync.NewCond(&m.mu)
	return m, nil
}

// Name returns the configured component name.
func (m *Manager) Name() string { return m.cfg.name }

// Pool returns the underlying *pgxpool.Pool if initialized from a real pool or DSN.
func (m *Manager) Pool() *pgxpool.Pool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.realPool
}

// Stat returns current pgxpool statistics, or nil when backed by a fake pool.
func (m *Manager) Stat() *pgxpool.Stat {
	p := m.Pool()
	if p == nil {
		return nil
	}
	return p.Stat()
}

// TxFromContext returns the active pgx.Tx owned by this Manager, or ErrWrongPool.
func (m *Manager) TxFromContext(ctx context.Context) (pgx.Tx, bool, error) {
	if ctx == nil {
		return nil, false, errors.New("pgxdata: nil context")
	}
	entry, ok := ctx.Value(txKey{}).(txEntry)
	if !ok {
		return nil, false, nil
	}
	if entry.owner != m {
		return nil, false, ErrWrongPool
	}
	realTx, ok := entry.tx.(pgx.Tx)
	return realTx, ok, nil
}

// OnStart ensures the pool is initialized and verifies connectivity with Ping.
func (m *Manager) OnStart(ctx context.Context) error {
	if ctx == nil {
		return errors.New("pgxdata: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := m.ensurePool(ctx)
	if err != nil {
		return err
	}
	if err := p.Ping(ctx); err != nil {
		return fmt.Errorf("pgxdata: ping on start: %w", err)
	}
	return nil
}

// OnStop closes the underlying pool if it was created by this Manager.
func (m *Manager) OnStop(ctx context.Context) error {
	if ctx == nil {
		return errors.New("pgxdata: nil context")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	p := m.pool
	owned := m.ownedPool
	m.cond.Broadcast()
	m.mu.Unlock()
	if owned && p != nil {
		p.Close()
	}
	return nil
}

// Health pings the database pool to verify readiness.
func (m *Manager) Health(ctx context.Context) error {
	if ctx == nil {
		return errors.New("pgxdata: nil context")
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultHealthTimeout)
		defer cancel()
	}
	p, err := m.ensurePool(ctx)
	if err != nil {
		return err
	}
	if err := p.Ping(ctx); err != nil {
		return fmt.Errorf("pgxdata: health ping: %w", err)
	}
	return nil
}

// WithinTx executes fn inside a transaction or standard SQL savepoint.
func (m *Manager) WithinTx(ctx context.Context, fn func(ctx context.Context) error, opts ...spi.TxOption) error {
	if ctx == nil {
		return errors.New("pgxdata: nil context")
	}
	if fn == nil {
		return errors.New("pgxdata: transaction callback must not be nil")
	}
	var resolved spi.TxOptions
	if err := contract.ApplyOptions(&resolved, opts, "pgxdata: nil tx option"); err != nil {
		return err
	}
	isoLevel, err := mapIsoLevel(resolved.Isolation)
	if err != nil {
		return err
	}

	if entry, ok := ctx.Value(txKey{}).(txEntry); ok {
		if entry.owner != m {
			return ErrWrongPool
		}
		if resolved.Isolation != spi.IsolationDefault && resolved.Isolation != entry.isolation {
			return fmt.Errorf(
				"pgxdata: nested transaction isolation %s incompatible with outer %s",
				resolved.Isolation, entry.isolation,
			)
		}
		if !resolved.ReadOnly && entry.readOnly {
			return errors.New("pgxdata: nested read-write transaction incompatible with read-only outer transaction")
		}
		if resolved.ReadOnly && !entry.readOnly {
			return errors.New("pgxdata: nested read-only transaction incompatible with read-write outer transaction")
		}
		if !resolved.Savepoint {
			return fn(ctx)
		}
		return m.withSavepoint(ctx, entry, fn)
	}

	p, err := m.ensurePool(ctx)
	if err != nil {
		return err
	}
	txOpts := pgx.TxOptions{IsoLevel: isoLevel}
	if resolved.ReadOnly {
		txOpts.AccessMode = pgx.ReadOnly
	}
	tx, err := p.BeginTx(ctx, txOpts)
	if err != nil {
		return fmt.Errorf("pgxdata: begin tx: %w", err)
	}
	txCtx := context.WithValue(ctx, txKey{}, txEntry{
		owner:     m,
		tx:        tx,
		isolation: resolved.Isolation,
		readOnly:  resolved.ReadOnly,
	})

	var runErr error
	panicked := true
	defer func() {
		if panicked {
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
			defer cancel()
			_ = tx.Rollback(rbCtx)
		}
	}()
	runErr = fn(txCtx)
	panicked = false

	if runErr != nil {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		rbErr := tx.Rollback(rbCtx)
		if rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			return errors.Join(runErr, fmt.Errorf("pgxdata: rollback: %w", rbErr))
		}
		return runErr
	}
	commitErr := ctx.Err()
	if commitErr == nil {
		commitErr = tx.Commit(ctx)
	}
	if commitErr != nil {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		if rbErr := tx.Rollback(rbCtx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			return errors.Join(
				fmt.Errorf("pgxdata: commit: %w", commitErr),
				fmt.Errorf("pgxdata: rollback: %w", rbErr),
			)
		}
		return fmt.Errorf("pgxdata: commit: %w", commitErr)
	}
	return nil
}

func (m *Manager) withSavepoint(ctx context.Context, entry txEntry, fn func(context.Context) error) error {
	spName := fmt.Sprintf("ggo_sp_%d", m.spSeq.Add(1))
	if _, err := entry.tx.Exec(ctx, "SAVEPOINT "+spName); err != nil {
		return fmt.Errorf("pgxdata: create savepoint %s: %w", spName, err)
	}
	spCtx := context.WithValue(ctx, txKey{}, txEntry{
		owner:     m,
		tx:        entry.tx,
		isolation: entry.isolation,
		readOnly:  entry.readOnly,
	})

	panicked := true
	defer func() {
		if panicked {
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
			defer cancel()
			if _, rbErr := entry.tx.Exec(rbCtx, "ROLLBACK TO SAVEPOINT "+spName); rbErr == nil {
				_, _ = entry.tx.Exec(rbCtx, "RELEASE SAVEPOINT "+spName)
			}
		}
	}()
	err := fn(spCtx)
	panicked = false

	if err != nil {
		canceled := ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		if _, rbErr := entry.tx.Exec(rbCtx, "ROLLBACK TO SAVEPOINT "+spName); rbErr != nil {
			if canceled && errors.Is(rbErr, pgx.ErrTxClosed) {
				return err
			}
			return errors.Join(err, fmt.Errorf("pgxdata: rollback savepoint %s: %w", spName, rbErr))
		}
		if _, relErr := entry.tx.Exec(rbCtx, "RELEASE SAVEPOINT "+spName); relErr != nil {
			if canceled && errors.Is(relErr, pgx.ErrTxClosed) {
				return err
			}
			return errors.Join(err, fmt.Errorf("pgxdata: release savepoint %s: %w", spName, relErr))
		}
		return err
	}
	if _, relErr := entry.tx.Exec(ctx, "RELEASE SAVEPOINT "+spName); relErr != nil {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		_ = entry.tx.Rollback(rbCtx)
		return fmt.Errorf("pgxdata: release savepoint %s: %w", spName, relErr)
	}
	return nil
}

func (m *Manager) ensurePool(ctx context.Context) (poolIface, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	for {
		if m.closed {
			m.mu.Unlock()
			return nil, errors.New("pgxdata: manager closed")
		}
		if m.pool != nil {
			p := m.pool
			m.mu.Unlock()
			return p, nil
		}
		if !m.initing {
			m.initing = true
			break
		}
		m.cond.Wait()
	}
	factory := m.cfg.poolFactory
	poolCfg := m.cfg.poolCfg
	m.mu.Unlock()

	var (
		realPool *pgxpool.Pool
		newPool  poolIface
		err      error
	)
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("pgxdata: open pool panic: %v", r)
			}
		}()
		if factory != nil {
			newPool, err = factory(ctx)
		} else {
			realPool, err = pgxpool.NewWithConfig(ctx, poolCfg.Copy())
			if err == nil {
				newPool = pgxPoolAdapter{pool: realPool}
			}
		}
	}()

	m.mu.Lock()
	m.initing = false
	defer func() {
		m.cond.Broadcast()
		m.mu.Unlock()
	}()
	if err != nil {
		return nil, fmt.Errorf("pgxdata: open pool: %w", err)
	}
	if m.closed {
		newPool.Close()
		return nil, errors.New("pgxdata: manager closed during init")
	}
	m.realPool = realPool
	m.pool = newPool
	m.ownedPool = true
	return m.pool, nil
}

func mapIsoLevel(level spi.IsolationLevel) (pgx.TxIsoLevel, error) {
	switch level {
	case spi.IsolationDefault:
		return "", nil
	case spi.IsolationReadUncommitted:
		return pgx.ReadUncommitted, nil
	case spi.IsolationReadCommitted:
		return pgx.ReadCommitted, nil
	case spi.IsolationWriteCommitted:
		return "", errors.New("pgxdata: isolation level WriteCommitted is not supported by PostgreSQL")
	case spi.IsolationRepeatableRead, spi.IsolationSnapshot:
		return pgx.RepeatableRead, nil
	case spi.IsolationSerializable, spi.IsolationLinearizable:
		return pgx.Serializable, nil
	default:
		return "", fmt.Errorf("pgxdata: unsupported isolation level %s", level)
	}
}
