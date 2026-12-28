// Package pgxdata adapts github.com/jackc/pgx/v5/pgxpool to core/spi.TxManager
// and core/host.Component with same-pool isolation, standard SQL savepoints,
// and panic rollback using context.WithoutCancel.
package pgxdata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultName     = "pgx"
	rollbackTimeout = 5 * time.Second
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

func (a pgxPoolAdapter) Ping(ctx context.Context) error { return a.pool.Ping(ctx) }
func (a pgxPoolAdapter) Close()                         { a.pool.Close() }
func (a pgxPoolAdapter) BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgxTx, error) {
	return a.pool.BeginTx(ctx, txOptions)
}

type txKey struct{}

type txEntry struct {
	owner     *Manager
	tx        pgxTx
	depth     int
	isolation sql.IsolationLevel
	readOnly  bool
}

// Option configures a pgx Manager.
type Option func(*config) error

type config struct {
	name        string
	dsn         string
	realPool    *pgxpool.Pool
	pool        poolIface
	poolFactory func(context.Context) (poolIface, error)
}

func WithName(name string) Option {
	return func(c *config) error {
		if name == "" {
			return errors.New("pgxdata: name must be non-empty")
		}
		c.name = name
		return nil
	}
}

func WithDSN(dsn string) Option {
	return func(c *config) error {
		if dsn == "" {
			return errors.New("pgxdata: dsn must be non-empty")
		}
		c.dsn = dsn
		return nil
	}
}

func WithPool(pool *pgxpool.Pool) Option {
	return func(c *config) error {
		if pool == nil {
			return errors.New("pgxdata: pool must not be nil")
		}
		c.realPool = pool
		c.pool = pgxPoolAdapter{pool: pool}
		return nil
	}
}

func withPool(pool poolIface) Option {
	return func(c *config) error {
		if pool == nil {
			return errors.New("pgxdata: pool must not be nil")
		}
		c.pool = pool
		return nil
	}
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
	cfg      config
	mu       sync.Mutex
	realPool *pgxpool.Pool
	pool     poolIface
	closed   bool
}

// New constructs a validated pgx Manager.
func New(opts ...Option) (*Manager, error) {
	cfg := config{name: defaultName}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("pgxdata: nil option")
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	if cfg.pool == nil && cfg.dsn == "" && cfg.poolFactory == nil {
		return nil, errors.New("pgxdata: either pool or dsn is required")
	}
	return &Manager{cfg: cfg, realPool: cfg.realPool, pool: cfg.pool}, nil
}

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

func (m *Manager) OnStart(ctx context.Context) error {
	p, err := m.ensurePool(ctx)
	if err != nil {
		return err
	}
	if err := p.Ping(ctx); err != nil {
		return fmt.Errorf("pgxdata: ping on start: %w", err)
	}
	return nil
}

func (m *Manager) OnStop(_ context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	p := m.pool
	m.mu.Unlock()
	if p != nil {
		p.Close()
	}
	return nil
}

func (m *Manager) Health(ctx context.Context) error {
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
	if fn == nil {
		return errors.New("pgxdata: transaction callback must not be nil")
	}
	var resolved spi.TxOptions
	for _, opt := range opts {
		if opt == nil {
			return errors.New("pgxdata: nil tx option")
		}
		if err := opt(&resolved); err != nil {
			return err
		}
	}

	if entry, ok := ctx.Value(txKey{}).(txEntry); ok {
		if entry.owner != m {
			return ErrWrongPool
		}
		if resolved.Isolation != sql.LevelDefault && isoRank(resolved.Isolation) > isoRank(entry.isolation) {
			return fmt.Errorf("pgxdata: nested transaction requires stricter isolation %s than outer %s", resolved.Isolation, entry.isolation)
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
	txOpts := pgx.TxOptions{IsoLevel: mapIsoLevel(resolved.Isolation)}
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
		depth:     1,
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
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pgxdata: commit: %w", err)
	}
	return nil
}

func (m *Manager) withSavepoint(ctx context.Context, entry txEntry, fn func(context.Context) error) error {
	nextDepth := entry.depth + 1
	spName := fmt.Sprintf("sp_%d", nextDepth)
	if _, err := entry.tx.Exec(ctx, "SAVEPOINT "+spName); err != nil {
		return fmt.Errorf("pgxdata: create savepoint %s: %w", spName, err)
	}
	spCtx := context.WithValue(ctx, txKey{}, txEntry{
		owner:     m,
		tx:        entry.tx,
		depth:     nextDepth,
		isolation: entry.isolation,
		readOnly:  entry.readOnly,
	})

	panicked := true
	defer func() {
		if panicked {
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
			defer cancel()
			_, _ = entry.tx.Exec(rbCtx, "ROLLBACK TO SAVEPOINT "+spName)
			_, _ = entry.tx.Exec(rbCtx, "RELEASE SAVEPOINT "+spName)
		}
	}()
	err := fn(spCtx)
	panicked = false

	if err != nil {
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		_, rbErr := entry.tx.Exec(rbCtx, "ROLLBACK TO SAVEPOINT "+spName)
		_, relErr := entry.tx.Exec(rbCtx, "RELEASE SAVEPOINT "+spName)
		return errors.Join(err, rbErr, relErr)
	}
	if _, relErr := entry.tx.Exec(ctx, "RELEASE SAVEPOINT "+spName); relErr != nil {
		return fmt.Errorf("pgxdata: release savepoint %s: %w", spName, relErr)
	}
	return nil
}

func (m *Manager) ensurePool(ctx context.Context) (poolIface, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errors.New("pgxdata: manager closed")
	}
	if m.pool != nil {
		p := m.pool
		m.mu.Unlock()
		return p, nil
	}
	dsn := m.cfg.dsn
	factory := m.cfg.poolFactory
	m.mu.Unlock()

	var (
		realPool *pgxpool.Pool
		newPool  poolIface
		err      error
	)
	if factory != nil {
		newPool, err = factory(ctx)
	} else {
		realPool, err = pgxpool.New(ctx, dsn)
		if err == nil {
			newPool = pgxPoolAdapter{pool: realPool}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("pgxdata: open pool: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		newPool.Close()
		return nil, errors.New("pgxdata: manager closed during init")
	}
	if m.pool != nil {
		newPool.Close()
		return m.pool, nil
	}
	m.realPool = realPool
	m.pool = newPool
	return m.pool, nil
}

func isoRank(level sql.IsolationLevel) int {
	switch level {
	case sql.LevelReadUncommitted:
		return 1
	case sql.LevelDefault, sql.LevelReadCommitted:
		return 2
	case sql.LevelRepeatableRead:
		return 3
	case sql.LevelSerializable, sql.LevelLinearizable:
		return 4
	default:
		return int(level)
	}
}

func mapIsoLevel(level sql.IsolationLevel) pgx.TxIsoLevel {
	switch level {
	case sql.LevelReadUncommitted:
		return pgx.ReadUncommitted
	case sql.LevelReadCommitted:
		return pgx.ReadCommitted
	case sql.LevelRepeatableRead:
		return pgx.RepeatableRead
	case sql.LevelSerializable, sql.LevelLinearizable:
		return pgx.Serializable
	default:
		return ""
	}
}
