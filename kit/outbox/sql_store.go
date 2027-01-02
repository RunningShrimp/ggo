// Package outbox records events in the producer's transaction and leases due
// events to workers. Apply postgres.sql or sqlite.sql before opening a store.
package outbox

import (
	"cmp"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

//go:embed sqlite.sql
var sqliteDDL string

//go:embed postgres.sql
var postgresDDL string

// SQLiteSchema returns the bundled DDL for local SQLite databases.
func SQLiteSchema() string { return sqliteDDL }

// PostgresSchema returns the bundled DDL for PostgreSQL databases.
func PostgresSchema() string { return postgresDDL }

// DBTX is the minimal database/sql interface used by SQLStore.
type DBTX interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// TxExtractor returns the active transaction from ctx, or nil if none exists.
type TxExtractor func(context.Context) DBTX

// Status represents the lifecycle state of an outbox record.
type Status string

// Dialect selects SQL placeholder and timestamp formatting rules.
type Dialect string

const (
	StatusPending    Status  = "pending"
	StatusLeased     Status  = "leased"
	StatusPublished  Status  = "published"
	StatusDeadLetter Status  = "dead_letter"
	DialectPostgres  Dialect = "postgres"
	DialectSQLite    Dialect = "sqlite"
)

// Record describes a persisted outbox event.
type Record struct {
	ID, AggregateID, Tenant, Topic, Key     string
	EventType, Source, Subject, ContentType string
	IdempotencyKey, TraceParent             string
	Headers                                 map[string]string
	Payload                                 []byte
	Status                                  Status
	Attempts, MaxAttempts                   int
	LockedBy                                string
	LockedUntil, NextAttemptAt              time.Time
	LastError                               string
	CreatedAt, PublishedAt                  time.Time
}

// ClaimRequest specifies leasing parameters for Store.Claim.
type ClaimRequest struct {
	OwnerID  string
	Limit    int
	LeaseTTL time.Duration
	Now      time.Time
}

// Store persists outbox records and transitions leased records to terminal or retry states.
type Store interface {
	Enqueue(ctx context.Context, rec Record) error
	Claim(ctx context.Context, req ClaimRequest) ([]Record, error)
	MarkPublished(ctx context.Context, id, ownerID string, publishedAt time.Time) error
	Reschedule(ctx context.Context, id, ownerID string, attempts int, nextAttemptAt time.Time, lastErr string) error
	MarkDeadLetter(ctx context.Context, id, ownerID string, attempts int, lastErr string, at time.Time) error
}

// SQLStore implements Store and InboxStore against PostgreSQL or SQLite.
type SQLStore struct {
	db           *sql.DB
	dialect      Dialect
	table, inbox string
	tx           TxExtractor
	attempts     int
	now          func() time.Time
}

// SQLStoreOption configures a SQLStore.
type SQLStoreOption func(*SQLStore) error

// WithDB sets the underlying *sql.DB connection pool.
func WithDB(db *sql.DB) SQLStoreOption { return func(s *SQLStore) error { s.db = db; return nil } }

// WithDialect selects DialectPostgres (default) or DialectSQLite.
func WithDialect(d Dialect) SQLStoreOption {
	return func(s *SQLStore) error { s.dialect = d; return nil }
}

// WithTableName overrides the outbox table name.
func WithTableName(name string) SQLStoreOption {
	return func(s *SQLStore) error { s.table = name; return nil }
}

// WithInboxTableName overrides the inbox table name.
func WithInboxTableName(name string) SQLStoreOption {
	return func(s *SQLStore) error { s.inbox = name; return nil }
}

// WithTxExtractor supplies the hook used to join caller transactions.
func WithTxExtractor(fn TxExtractor) SQLStoreOption {
	return func(s *SQLStore) error { s.tx = fn; return nil }
}

// WithDefaultMaxAttempts sets the default max_attempts value for enqueued records.
func WithDefaultMaxAttempts(n int) SQLStoreOption {
	return func(s *SQLStore) error { s.attempts = n; return nil }
}

// WithSQLClock overrides the clock used by Enqueue, Reschedule, and MarkSeen.
func WithSQLClock(fn func() time.Time) SQLStoreOption {
	return contract.CheckedOption(fn != nil, "outbox: nil clock", func(s *SQLStore) { s.now = fn })
}

var validSQLIdent = regexp.MustCompile("^[a-z_][a-z0-9_]*$")

const sqliteTimeLayout = "2006-01-02T15:04:05.000000000Z"

func (s *SQLStore) ts(t time.Time) any {
	u := t.UTC()
	if s.dialect == DialectSQLite {
		return u.Format(sqliteTimeLayout)
	}
	return u
}

// NewSQLStore constructs and validates a SQLStore.
func NewSQLStore(opts ...SQLStoreOption) (*SQLStore, error) {
	s := &SQLStore{
		dialect:  DialectPostgres,
		table:    "ggo_outbox",
		inbox:    "ggo_inbox",
		attempts: 8,
		tx:       func(context.Context) DBTX { return nil },
		now:      time.Now,
	}
	if err := contract.ApplyOptions(s, opts, "outbox: nil option"); err != nil {
		return nil, err
	}
	if s.db == nil || s.tx == nil || s.now == nil || s.attempts < 1 ||
		!validSQLIdent.MatchString(s.table) || !validSQLIdent.MatchString(s.inbox) || s.table == s.inbox {
		return nil, errors.New("outbox: invalid database, extractor, attempts or table name")
	}
	switch s.dialect {
	case DialectSQLite:
		slog.Warn("outbox: SQLite is for local development, use PostgreSQL for multiple replicas")
	case DialectPostgres:
	default:
		return nil, errors.New("outbox: unsupported SQL dialect")
	}
	return s, nil
}

func (s *SQLStore) executor(ctx context.Context) DBTX {
	if tx := s.tx(ctx); !contract.IsNil(tx) {
		return tx
	}
	return s.db
}

func (s *SQLStore) query(q string) string {
	if s.dialect == DialectSQLite {
		return strings.ReplaceAll(q, "$", "?")
	}
	return q
}

const fields = "id,aggregate_id,tenant,topic,msg_key,event_type,source,subject,content_type," +
	"idempotency_key,traceparent,headers_json,payload,max_attempts,next_attempt_at,created_at"

// Enqueue inserts a pending outbox record using the active transaction in ctx if any.
func (s *SQLStore) Enqueue(ctx context.Context, r Record) error {
	if r.ID == "" || r.Topic == "" || r.MaxAttempts < 0 {
		return errors.New("outbox: invalid event")
	}
	created := cmp.Or(r.CreatedAt, s.now()).UTC()
	if r.Payload == nil {
		r.Payload = []byte{}
	}
	if r.Headers == nil {
		r.Headers = map[string]string{}
	}
	h, err := json.Marshal(r.Headers)
	if err != nil {
		return err
	}
	q := "INSERT INTO " + s.table + " (" + fields + ") VALUES " +
		"($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)"
	_, err = s.executor(ctx).ExecContext(
		ctx, s.query(q),
		r.ID, r.AggregateID, r.Tenant, r.Topic, r.Key,
		r.EventType, r.Source, r.Subject, cmp.Or(r.ContentType, "application/json"),
		r.IdempotencyKey, r.TraceParent, string(h), r.Payload,
		cmp.Or(r.MaxAttempts, s.attempts), s.ts(cmp.Or(r.NextAttemptAt, created)), s.ts(created),
	)
	return err
}

// Claim leases one batch of due or expired records using a single UPDATE.
// PostgreSQL locks the selected rows in order with SKIP LOCKED, while SQLite
// serializes writers and materializes the selected IDs.
func (s *SQLStore) Claim(ctx context.Context, req ClaimRequest) ([]Record, error) {
	if req.OwnerID == "" || req.Limit <= 0 || req.Limit > 1000 || req.LeaseTTL <= 0 || req.Now.IsZero() {
		return nil, errors.New("outbox: invalid lease request")
	}
	due := "SELECT id FROM " + s.table +
		" WHERE (status='pending' AND next_attempt_at <= $1)" +
		" OR (status='leased' AND locked_until <= $1)" +
		" ORDER BY next_attempt_at, created_at, id LIMIT $2"
	if s.dialect == DialectPostgres {
		due += " FOR UPDATE SKIP LOCKED"
	}
	q := "UPDATE " + s.table +
		" SET status='leased',locked_by=$3,locked_until=$4" +
		" WHERE id IN (" + due + ") RETURNING " + fields + ",attempts,last_error"
	now := req.Now.UTC()
	rows, err := s.db.QueryContext(ctx, s.query(q), s.ts(now), req.Limit, req.OwnerID, s.ts(now.Add(req.LeaseTTL)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []Record
	for rows.Next() {
		r := Record{Status: StatusLeased, LockedBy: req.OwnerID, LockedUntil: now.Add(req.LeaseTTL)}
		var headers []byte
		if err := rows.Scan(
			&r.ID, &r.AggregateID, &r.Tenant, &r.Topic, &r.Key, &r.EventType,
			&r.Source, &r.Subject, &r.ContentType, &r.IdempotencyKey, &r.TraceParent,
			&headers, &r.Payload, &r.MaxAttempts, &r.NextAttemptAt, &r.CreatedAt,
			&r.Attempts, &r.LastError,
		); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(headers, &r.Headers); err != nil {
			return nil, err
		}
		batch = append(batch, r)
	}
	return batch, rows.Err()
}

func (s *SQLStore) settle(ctx context.Context, change, fence string, args ...any) error {
	q := "UPDATE " + s.table + " SET locked_by='',locked_until=NULL," + change +
		" WHERE id=$1 AND ((status='leased' AND locked_by=$2" + fence +
		") OR (status='published' AND $3='published'))"
	res, err := s.db.ExecContext(ctx, s.query(q), args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return errors.New("outbox: lease not held")
	}
	return err
}

// MarkPublished transitions a still-leased record to StatusPublished.
func (s *SQLStore) MarkPublished(ctx context.Context, id, ownerID string, publishedAt time.Time) error {
	return s.settle(
		ctx,
		"status=$3,published_at=COALESCE(published_at,$4)",
		" AND locked_until > $4",
		id, ownerID, StatusPublished, s.ts(publishedAt),
	)
}

// Reschedule returns a still-leased record to StatusPending for a future retry.
func (s *SQLStore) Reschedule(
	ctx context.Context, id, ownerID string, attempts int, nextAttemptAt time.Time, lastErr string,
) error {
	// Compare locked_until against current time ($7), not the future nextAttemptAt ($5).
	return s.fail(
		ctx, id, ownerID, StatusPending, " AND locked_until > $7",
		attempts, nextAttemptAt, lastErr, s.ts(s.now().UTC()),
	)
}

// PurgePublished removes one bounded batch of published outbox rows older than before.
func (s *SQLStore) PurgePublished(ctx context.Context, before time.Time) (int64, error) {
	if before.IsZero() {
		return 0, errors.New("outbox: zero purge time")
	}
	q := "DELETE FROM " + s.table +
		" WHERE status='published' AND published_at < $1 AND id IN (" +
		"SELECT id FROM " + s.table +
		" WHERE status='published' AND published_at < $1 ORDER BY published_at LIMIT 500)"
	res, err := s.executor(ctx).ExecContext(ctx, s.query(q), s.ts(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// MarkDeadLetter transitions a still-leased record to StatusDeadLetter.
func (s *SQLStore) MarkDeadLetter(
	ctx context.Context, id, ownerID string, attempts int, lastErr string, at time.Time,
) error {
	return s.fail(ctx, id, ownerID, StatusDeadLetter, " AND locked_until > $5", attempts, at, lastErr)
}

func (s *SQLStore) fail(
	ctx context.Context, id, ownerID string, status Status, fence string,
	attempts int, at time.Time, lastErr string, extraArgs ...any,
) error {
	if attempts < 0 {
		return errors.New("outbox: negative attempts")
	}
	args := append([]any{id, ownerID, status, attempts, s.ts(at), lastErr}, extraArgs...)
	return s.settle(ctx, "status=$3,attempts=$4,next_attempt_at=$5,last_error=$6", fence, args...)
}
