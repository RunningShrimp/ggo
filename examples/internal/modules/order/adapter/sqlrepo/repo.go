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
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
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
);

CREATE TABLE IF NOT EXISTS order_outbox (
	id              TEXT PRIMARY KEY,
	aggregate_id    TEXT NOT NULL,
	tenant          TEXT NOT NULL,
	topic           TEXT NOT NULL,
	idempotency_key TEXT NOT NULL DEFAULT '',
	payload         TEXT NOT NULL,
	created_at      INTEGER NOT NULL
);`

// InitSchema creates the orders and order_outbox tables idempotently.
func InitSchema(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("order/sqlrepo: nil db")
	}
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("order/sqlrepo: init schema: %w", err)
	}
	return nil
}

// Repo implements domain.OrderRepo and domain.OutboxWriter against *sql.DB.
type Repo struct {
	db *sql.DB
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
	return r, nil
}

func (r *Repo) Create(ctx context.Context, o *domain.Order) error {
	var idem sql.NullString
	if o.IdempotencyKey != "" {
		idem = sql.NullString{String: o.IdempotencyKey, Valid: true}
	}
	exec := sqltx.Executor(ctx, r.db)
	_, err := exec.ExecContext(ctx,
		`INSERT INTO orders (id, tenant, owner_id, sku, quantity, unit_cents, amount_cents, status, idempotency_key, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.ID, o.Tenant, o.OwnerID, o.SKU, o.Quantity, o.UnitCents, o.AmountCents, string(o.Status), idem, o.ExpiresAt.UnixNano(), o.CreatedAt.UnixNano())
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
		`SELECT id, tenant, owner_id, sku, quantity, unit_cents, amount_cents, status, COALESCE(idempotency_key, ''), expires_at, created_at
		 FROM orders WHERE tenant = ? AND id = ?`, tenant, id)
	return scanOrder(row)
}

func (r *Repo) FindByIdempotencyKey(ctx context.Context, tenant, key string) (*domain.Order, error) {
	row := sqltx.Executor(ctx, r.db).QueryRowContext(ctx,
		`SELECT id, tenant, owner_id, sku, quantity, unit_cents, amount_cents, status, COALESCE(idempotency_key, ''), expires_at, created_at
		 FROM orders WHERE tenant = ? AND idempotency_key = ?`, tenant, key)
	return scanOrder(row)
}

func scanOrder(row *sql.Row) (*domain.Order, error) {
	var (
		o                  domain.Order
		status             string
		expiresAt, created int64
	)
	err := row.Scan(&o.ID, &o.Tenant, &o.OwnerID, &o.SKU, &o.Quantity, &o.UnitCents, &o.AmountCents, &status, &o.IdempotencyKey, &expiresAt, &created)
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
	_, err := sqltx.Executor(ctx, r.db).ExecContext(ctx,
		`INSERT INTO order_outbox (id, aggregate_id, tenant, topic, idempotency_key, payload, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		evt.ID, evt.AggregateID, evt.Tenant, evt.Topic, evt.IdempotencyKey, string(evt.Payload), evt.CreatedAt.UnixNano())
	if err != nil {
		return fmt.Errorf("order/sqlrepo: write outbox: %w", err)
	}
	return nil
}

// CountOutbox returns the number of recorded outbox events for a given order and topic.
func (r *Repo) CountOutbox(ctx context.Context, tenant, aggregateID, topic string) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM order_outbox WHERE tenant = ? AND aggregate_id = ? AND topic = ?`,
		tenant, aggregateID, topic).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("order/sqlrepo: count outbox: %w", err)
	}
	return n, nil
}
