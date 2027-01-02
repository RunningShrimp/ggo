// Package sqltx propagates SQL transactions via context keyed by connection pool.
package sqltx

import (
	"context"
	"database/sql"
)

type key struct{}
type entry struct {
	db   *sql.DB
	tx   *sql.Tx
	prev *entry
}

// DBTX is satisfied by *sql.DB and *sql.Tx (sqlc compatible).
type DBTX interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	PrepareContext(context.Context, string) (*sql.Stmt, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// WithTx pushes a (db, tx) association onto ctx so multiple independent pools can coexist.
func WithTx(ctx context.Context, db *sql.DB, tx *sql.Tx) context.Context {
	prev, _ := ctx.Value(key{}).(*entry)
	return context.WithValue(ctx, key{}, &entry{db: db, tx: tx, prev: prev})
}

// Executor returns the innermost transaction bound to db in ctx, or db if none matches.
func Executor(ctx context.Context, db *sql.DB) DBTX {
	if ctx != nil && db != nil {
		for e, _ := ctx.Value(key{}).(*entry); e != nil; e = e.prev {
			if e.db == db && e.tx != nil {
				return e.tx
			}
		}
	}
	return db
}

// Current returns the innermost transaction in ctx, or nil if none exists.
func Current(ctx context.Context) *sql.Tx {
	if ctx == nil {
		return nil
	}
	if e, _ := ctx.Value(key{}).(*entry); e != nil {
		return e.tx
	}
	return nil
}
