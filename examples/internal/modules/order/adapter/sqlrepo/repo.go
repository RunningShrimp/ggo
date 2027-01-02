// Package sqlrepo persists orders and transactional outbox events using database/sql and kit/data/sqltx.
package sqlrepo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/examples/internal/modules/order/domain"
	"github.com/RunningShrimp/ggo/kit/client"
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
	"github.com/RunningShrimp/ggo/kit/outbox"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS orders (
	id              TEXT PRIMARY KEY,
	tenant          TEXT NOT NULL,
	owner_id        TEXT NOT NULL,
	sku             TEXT NOT NULL,
	quantity        INTEGER NOT NULL,
	unit_cents      INTEGER NOT NULL,
	amount_cents    INTEGER NOT NULL,
	status          TEXT NOT NULL,
	idempotency_key TEXT,
	expires_at      INTEGER NOT NULL,
	created_at      INTEGER NOT NULL,
	UNIQUE(tenant, idempotency_key)
);`

// InitSchema upgrades legacy rows without resetting published or in-flight records.
func InitSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("order/sqlrepo: nil db")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, schemaSQL+outbox.SQLiteSchema()); err != nil {
		return fmt.Errorf("order/sqlrepo: init schema: %w", err)
	}
	var legacy bool
	const legacyQ = "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='order_outbox')"
	if err = tx.QueryRowContext(ctx, legacyQ).Scan(&legacy); err != nil {
		return err
	}
	if legacy {
		_, err = tx.ExecContext(ctx, `INSERT INTO ggo_outbox (
    id, aggregate_id, tenant, topic, msg_key, event_type, source, subject,
    idempotency_key, payload, created_at, status, published_at)
    SELECT id, aggregate_id, tenant, topic, aggregate_id, topic, '/orders', aggregate_id,
     idempotency_key, CAST(payload AS BLOB),
     strftime('%Y-%m-%d %H:%M:%f',created_at/1e9,'unixepoch'),
     CASE WHEN published_at=0 THEN 'pending' ELSE 'published' END,
     strftime('%Y-%m-%d %H:%M:%f',NULLIF(published_at,0)/1e9,'unixepoch')
    FROM order_outbox WHERE true ON CONFLICT(id) DO NOTHING`)
		if err != nil {
			return fmt.Errorf("order/sqlrepo: migrate outbox: %w", err)
		}
	}
	return tx.Commit()
}

// Repo implements domain.OrderRepo and domain.OutboxWriter against *sql.DB.
type Repo struct {
	db            *sql.DB
	Outbox        *outbox.SQLStore
	traceInjector func(context.Context, map[string]string)
}

var (
	_ domain.OrderRepo    = (*Repo)(nil)
	_ domain.OutboxWriter = (*Repo)(nil)
)

// Option configures Repo construction (GGO008).
type Option func(*Repo) error

// WithDB injects the SQL connection pool.
func WithDB(db *sql.DB) Option {
	return func(r *Repo) error {
		if db == nil {
			return errors.New("order/sqlrepo: nil db")
		}
		r.db = db
		return nil
	}
}

// WithTraceInjector injects an optional propagator for outbound outbox headers.
func WithTraceInjector(fn func(context.Context, map[string]string)) Option {
	return func(r *Repo) error {
		if fn == nil {
			return errors.New("order/sqlrepo: nil trace injector")
		}
		r.traceInjector = fn
		return nil
	}
}

// New constructs a Repo backed by db.
func New(opts ...Option) (*Repo, error) {
	r := &Repo{}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("order/sqlrepo: nil option")
		}
		if err := opt(r); err != nil {
			return nil, err
		}
	}
	if r.db == nil {
		return nil, errors.New("order/sqlrepo: db is required")
	}
	store, err := outbox.NewSQLStore(outbox.WithDB(r.db), outbox.WithDialect(outbox.DialectSQLite),
		outbox.WithTxExtractor(func(ctx context.Context) outbox.DBTX { return sqltx.Executor(ctx, r.db) }))
	if err != nil {
		return nil, err
	}
	r.Outbox = store
	return r, nil
}

func (r *Repo) Create(ctx context.Context, o *domain.Order) error {
	var idem sql.NullString
	if o.IdempotencyKey != "" {
		idem = sql.NullString{String: o.IdempotencyKey, Valid: true}
	}
	exec := sqltx.Executor(ctx, r.db)
	_, err := exec.ExecContext(ctx,
		`INSERT INTO orders (
			id, tenant, owner_id, sku, quantity, unit_cents, amount_cents,
			status, idempotency_key, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.ID, o.Tenant, o.OwnerID, o.SKU, o.Quantity, o.UnitCents, o.AmountCents,
		string(o.Status), idem, o.ExpiresAt.UnixNano(), o.CreatedAt.UnixNano())
	if err != nil {
		msg := err.Error()
		if strings.Contains(strings.ToUpper(msg), "UNIQUE") && strings.Contains(strings.ToLower(msg), "idempotency_key") {
			return domain.ErrIdempotencyConflict
		}
		return fmt.Errorf("order/sqlrepo: insert order: %w", err)
	}
	return nil
}

func (r *Repo) FindByID(ctx context.Context, tenant, id string) (*domain.Order, error) {
	row := sqltx.Executor(ctx, r.db).QueryRowContext(ctx,
		`SELECT id, tenant, owner_id, sku, quantity, unit_cents, amount_cents, status,
			COALESCE(idempotency_key, ''), expires_at, created_at
		 FROM orders WHERE tenant = ? AND id = ?`, tenant, id)
	return scanOrder(row)
}

func (r *Repo) FindByIdempotencyKey(ctx context.Context, tenant, key string) (*domain.Order, error) {
	row := sqltx.Executor(ctx, r.db).QueryRowContext(ctx,
		`SELECT id, tenant, owner_id, sku, quantity, unit_cents, amount_cents, status,
			COALESCE(idempotency_key, ''), expires_at, created_at
		 FROM orders WHERE tenant = ? AND idempotency_key = ?`, tenant, key)
	return scanOrder(row)
}

func scanOrder(row *sql.Row) (*domain.Order, error) {
	var (
		o                  domain.Order
		status             string
		expiresAt, created int64
	)
	err := row.Scan(
		&o.ID, &o.Tenant, &o.OwnerID, &o.SKU, &o.Quantity, &o.UnitCents,
		&o.AmountCents, &status, &o.IdempotencyKey, &expiresAt, &created,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("order/sqlrepo: scan order: %w", err)
	}
	o.Status = domain.Status(status)
	o.ExpiresAt = time.Unix(0, expiresAt).UTC()
	o.CreatedAt = time.Unix(0, created).UTC()
	return &o, nil
}

// TransitionStatus executes a tenant-scoped conditional state update.
func (r *Repo) TransitionStatus(ctx context.Context, tenant, id string, from, to domain.Status) (bool, error) {
	res, err := sqltx.Executor(ctx, r.db).ExecContext(ctx,
		`UPDATE orders SET status = ? WHERE tenant = ? AND id = ? AND status = ?`,
		string(to), tenant, id, string(from))
	if err != nil {
		return false, fmt.Errorf("order/sqlrepo: transition status: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("order/sqlrepo: rows affected: %w", err)
	}
	return n == 1, nil
}

// Write inserts an outbox event using the caller's active SQL transaction when present.
func (r *Repo) Write(ctx context.Context, evt domain.OutboxEvent) error {
	headers := map[string]string{}
	client.W3CTraceBaggagePropagator{}.Inject(ctx, headers)
	if r.traceInjector != nil {
		r.traceInjector(ctx, headers)
	}
	return r.Outbox.Enqueue(ctx, outbox.Record{
		ID: evt.ID, AggregateID: evt.AggregateID, Tenant: evt.Tenant, Topic: evt.Topic, Key: evt.AggregateID,
		EventType: evt.Topic, Source: "/orders", Subject: evt.AggregateID,
		TraceParent: headers["traceparent"], Headers: headers,
		IdempotencyKey: evt.IdempotencyKey, Payload: evt.Payload, CreatedAt: evt.CreatedAt,
	})
}

// CountOutbox returns the number of recorded outbox events for a given order and topic.
func (r *Repo) CountOutbox(ctx context.Context, tenant, aggregateID, topic string) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM ggo_outbox WHERE tenant = ? AND aggregate_id = ? AND topic = ?`,
		tenant, aggregateID, topic).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("order/sqlrepo: count outbox: %w", err)
	}
	return n, nil
}
