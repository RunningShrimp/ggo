package errstyle

import (
	"context"
	"errors"
	"fmt"
	s "log/slog"

	"github.com/RunningShrimp/ggo/core/contract"
)

func dup(ctx context.Context) error {
	err := doWork(ctx)
	if err != nil { // want `error is logged and returned in the same branch`
		s.ErrorContext(ctx, "work failed", "err", err)
		return err
	}
	return nil
}

func dupWrap(ctx context.Context) error {
	cause := doWork(ctx)
	if cause != nil { // want `error is logged and returned in the same branch`
		s.ErrorContext(ctx, "work failed", "err", cause)
		return fmt.Errorf("work: %w", cause)
	}
	return nil
}

func dupJoin(ctx context.Context) error {
	err := doWork(ctx)
	if err != nil { // want `error is logged and returned in the same branch`
		s.Log(ctx, s.LevelError, "work failed", "err", err)
		return errors.Join(err, errors.New("extra"))
	}
	return nil
}

func dupNamedReturn(ctx context.Context) (err error) {
	err = doWork(ctx)
	if err != nil { // want `error is logged and returned in the same branch`
		s.ErrorContext(ctx, "work failed", "err", err)
		return
	}
	return nil
}

func dupNestedIf(ctx context.Context) error {
	if err := doWork(ctx); err != nil { // want `error is logged and returned in the same branch`
		if isFatal(err) {
			s.ErrorContext(ctx, "fatal", "err", err)
			return err
		}
		return nil
	}
	return nil
}

func dupElseIf(ctx context.Context) error {
	if err := doWork(ctx); err != nil { // want `error is logged and returned in the same branch`
		if isFatal(err) {
			return nil
		} else if !isFatal(err) {
			s.ErrorContext(ctx, "else-if", "err", err)
			return err
		}
	}
	return nil
}

func dupSwitch(ctx context.Context, k int) error {
	if err := doWork(ctx); err != nil { // want `error is logged and returned in the same branch`
		switch k {
		case 1:
			s.ErrorContext(ctx, "switch", "err", err)
			return err
		}
	}
	return nil
}

func nestedEarlyReturn(ctx context.Context) error {
	if err := doWork(ctx); err != nil {
		if isFatal(err) {
			s.ErrorContext(ctx, "fatal", "err", err)
			return nil
		}
		return err
	}
	return nil
}

func rollbackLogOnly(ctx context.Context) error {
	if err := doWork(ctx); err != nil {
		if rbErr := rollback(); rbErr != nil {
			s.ErrorContext(ctx, "rollback failed", "err", rbErr)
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
		s.ErrorContext(ctx, "final boundary", "err", err)
		return nil
	}
	return nil
}

func doWork(context.Context) error { return nil }
func isFatal(error) bool           { return false }
func rollback() error              { return nil }

func loopContinueBreakPanic(ctx context.Context) error {
	for range 3 {
		if err := doWork(ctx); err != nil {
			if isFatal(err) {
				s.ErrorContext(ctx, "skip", "err", err)
				continue
			}
			if ctx.Err() != nil {
				s.ErrorContext(ctx, "stop", "err", err)
				break
			}
			if err.Error() == "boom" {
				s.ErrorContext(ctx, "panic", "err", err)
				panic(err)
			}
			return err
		}
	}
	return nil
}

func invertedGuard(ctx context.Context) error {
	err := doWork(ctx)
	if err == nil { // want `error is logged and returned in the same branch`
		return nil
	}
	s.ErrorContext(ctx, "failed", "err", err)
	return err
}

func compoundCond(ctx context.Context, retryable bool) error {
	err := doWork(ctx)
	if err != nil && !retryable { // want `error is logged and returned in the same branch`
		s.ErrorContext(ctx, "failed", "err", err)
		return err
	}
	return nil
}

func wrappedVarAndContractCause(ctx context.Context) error {
	err := doWork(ctx)
	if err != nil { // want `error is logged and returned in the same branch`
		w := fmt.Errorf("wrap: %w", err)
		s.ErrorContext(ctx, "failed", "err", err)
		return w
	}
	err = doWork(ctx)
	if err != nil { // want `error is logged and returned in the same branch`
		s.ErrorContext(ctx, "rollback failed", "err", err)
		return contract.NewError("INTERNAL").WithCause(err).WithHint("retry")
	}
	return nil
}

func logFnVarBypass(ctx context.Context) error {
	logErr := s.ErrorContext
	err := doWork(ctx)
	if err != nil { // want `error is logged and returned in the same branch`
		logErr(ctx, "via var", "err", err)
		return err
	}
	return nil
}
