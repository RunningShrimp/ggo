package errstyle

import (
	"context"
	"errors"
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

func dupWrap(ctx context.Context) error {
	cause := doWork(ctx)
	if cause != nil { // want `error is logged and returned in the same branch`
		slog.ErrorContext(ctx, "work failed", "err", cause)
		return fmt.Errorf("work: %w", cause)
	}
	return nil
}

func dupJoin(ctx context.Context) error {
	err := doWork(ctx)
	if err != nil { // want `error is logged and returned in the same branch`
		slog.Log(ctx, slog.LevelError, "work failed", "err", err)
		return errors.Join(err, errors.New("extra"))
	}
	return nil
}

func dupNamedReturn(ctx context.Context) (err error) {
	err = doWork(ctx)
	if err != nil { // want `error is logged and returned in the same branch`
		slog.ErrorContext(ctx, "work failed", "err", err)
		return
	}
	return nil
}

func nestedEarlyReturn(ctx context.Context) error {
	if err := doWork(ctx); err != nil {
		if isFatal(err) {
			slog.ErrorContext(ctx, "fatal", "err", err)
			return nil
		}
		return err
	}
	return nil
}

func rollbackLogOnly(ctx context.Context) error {
	if err := doWork(ctx); err != nil {
		if rbErr := rollback(); rbErr != nil {
			slog.ErrorContext(ctx, "rollback failed", "err", rbErr)
		}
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
func isFatal(error) bool           { return false }
func rollback() error              { return nil }
