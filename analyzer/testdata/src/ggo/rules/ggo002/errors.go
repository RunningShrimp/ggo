// Package errstyle exercises GGO002 alone: logging and returning the same
// error in one branch is double handling.
package errstyle

import (
	"context"
	"fmt"
	"log/slog"
)

func dup(ctx context.Context) error {
	err := doWork(ctx)
	if err != nil { // want `error is logged and returned in the same branch`
		slog.ErrorContext(ctx, "work failed", "err", err)
		return err
	}
	return nil
}

func wrapOnly(ctx context.Context) error {
	if err := doWork(ctx); err != nil {
		return fmt.Errorf("work: %w", err)
	}
	return nil
}

func logOnly(ctx context.Context) error {
	if err := doWork(ctx); err != nil {
		slog.ErrorContext(ctx, "final boundary", "err", err)
		return nil
	}
	return nil
}

func doWork(context.Context) error { return nil }
