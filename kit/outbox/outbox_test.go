package outbox_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/kit/outbox"
)

func TestOutboxSQLStore_InvalidTableNameRejected(t *testing.T) {
	db := new(sql.DB)
	for _, bad := range []string{"", "9events", "db.table", "Order", "e-v", "x; DROP TABLE orders", "a\n"} {
		for _, opt := range []outbox.SQLStoreOption{outbox.WithTableName(bad), outbox.WithInboxTableName(bad)} {
			if _, err := outbox.NewSQLStore(outbox.WithDB(db), opt); err == nil {
				t.Errorf("accepted table %q", bad)
			}
		}
	}
	for _, opt := range []outbox.SQLStoreOption{nil, outbox.WithDB(nil), outbox.WithDialect("other"), outbox.WithDefaultMaxAttempts(0), outbox.WithTxExtractor(nil)} {
		if _, err := outbox.NewSQLStore(outbox.WithDB(db), opt); err == nil {
			t.Error("invalid option accepted")
		}
	}
	if _, err := outbox.NewSQLStore(); err == nil {
		t.Fatal("missing DB")
	}
	if _, err := outbox.NewSQLStore(outbox.WithDB(db), outbox.WithTableName("_events_1"), outbox.WithInboxTableName("receipts")); err != nil {
		t.Fatal(err)
	}
}

type captureConn struct {
	mu      sync.Mutex
	queries []string
	args    [][]driver.NamedValue
	affErr  error
}

func (c *captureConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *captureConn) Driver() driver.Driver                        { return nil }
func (c *captureConn) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *captureConn) Close() error                                 { return nil }
func (c *captureConn) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *captureConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries = append(c.queries, q)
	c.args = append(c.args, args)
	return captureRes{affErr: c.affErr}, nil
}
func (c *captureConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries = append(c.queries, q)
	c.args = append(c.args, args)
	return emptyRows{}, nil
}

type captureRes struct{ affErr error }

func (r captureRes) LastInsertId() (int64, error) { return 0, nil }
func (r captureRes) RowsAffected() (int64, error) { return 1, r.affErr }

type emptyRows struct{}

func (emptyRows) Columns() []string         { return nil }
func (emptyRows) Close() error              { return nil }
func (emptyRows) Next([]driver.Value) error { return io.EOF }

func TestOutboxSQLStore_SQLiteTimestampFormatFencingAndInbox(t *testing.T) {
	cc := &captureConn{}
	db := sql.OpenDB(cc)
	defer db.Close()
	s, err := outbox.NewSQLStore(outbox.WithDB(db), outbox.WithDialect(outbox.DialectSQLite))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.Enqueue(t.Context(), outbox.Record{ID: "1", Topic: "t", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(t.Context(), outbox.ClaimRequest{OwnerID: "o1", Limit: 1, LeaseTTL: time.Minute, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkPublished(t.Context(), "1", "o1", now); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeadLetter(t.Context(), "1", "o1", 3, "boom", now); err != nil {
		t.Fatal(err)
	}
	future := now.Add(10 * time.Minute)
	if err := s.Reschedule(t.Context(), "1", "o1", 2, future, "retry"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PurgeExpired(t.Context(), time.Time{}); err == nil {
		t.Fatal("zero PurgeExpired time accepted")
	}
	want := now.UTC().Format("2006-01-02T15:04:05.000000000Z")
	cc.mu.Lock()
	enqTS, _ := cc.args[0][15].Value.(string)
	pubQ := cc.queries[2]
	dlQ := cc.queries[3]
	rsQ := cc.queries[4]
	rsNextTS, _ := cc.args[4][4].Value.(string)
	rsFenceTS, _ := cc.args[4][6].Value.(string)
	cc.mu.Unlock()
	if enqTS != want || strings.Contains(enqTS, "m=") {
		t.Fatalf("SQLite timestamp = %q, want %q", enqTS, want)
	}
	if !strings.Contains(pubQ, "locked_until >") ||
		!strings.Contains(dlQ, "locked_until >") ||
		!strings.Contains(rsQ, "locked_until > ?7") {
		t.Fatalf("missing locked_until fence: pub=%q dl=%q rs=%q", pubQ, dlQ, rsQ)
	}
	wantFuture := future.UTC().Format("2006-01-02T15:04:05.000000000Z")
	if rsNextTS != wantFuture || rsFenceTS == rsNextTS {
		t.Fatalf("Reschedule fence used wrong timestamp: next=%q fence=%q", rsNextTS, rsFenceTS)
	}
	if !strings.Contains(outbox.SQLiteSchema(), "strftime('%Y-%m-%dT%H:%M:%f000000Z','now')") ||
		strings.Contains(outbox.SQLiteSchema(), "CURRENT_TIMESTAMP") {
		t.Fatalf("sqlite schema defaults do not match sqliteTimeLayout:\n%s", outbox.SQLiteSchema())
	}

	// Reschedule fences against wall-clock time.Now().UTC(), unaffected by a skewed Claim timestamp.
	past := time.Date(2026, 11, 29, 12, 34, 56, 0, time.UTC)
	if _, err := s.Claim(t.Context(), outbox.ClaimRequest{OwnerID: "o1", Limit: 1, LeaseTTL: time.Minute, Now: past}); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC()
	if err := s.Reschedule(t.Context(), "1", "o1", 2, past.Add(time.Hour), "retry-past"); err != nil {
		t.Fatal(err)
	}
	after := time.Now().UTC()
	cc.mu.Lock()
	fenceStr, _ := cc.args[len(cc.args)-1][6].Value.(string)
	cc.mu.Unlock()
	fenceTS, err := time.Parse("2006-01-02T15:04:05.000000000Z", fenceStr)
	if err != nil {
		t.Fatalf("parse fence timestamp %q: %v", fenceStr, err)
	}
	if fenceTS.Before(before) || fenceTS.After(after) {
		t.Fatalf("Reschedule fence %v outside wall-clock [%v, %v]", fenceTS, before, after)
	}
	cc.mu.Lock()
	cc.affErr = errors.New("rows affected failed")
	cc.mu.Unlock()
	if dup, err := s.MarkSeen(t.Context(), "c", "k", time.Minute); err == nil || dup {
		t.Fatalf("MarkSeen RowsAffected error returned dup=%v err=%v", dup, err)
	}
}
