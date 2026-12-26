package data

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestRollbackUsesWithoutCancel deterministically proves rollbackTx detaches
// caller cancellation via context.WithoutCancel(ctx) while preserving a timeout.
func TestRollbackUsesWithoutCancel(t *testing.T) {
	m := &sqlTxManager{timeout: 2 * time.Second}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	var rbErr error
	var hasDeadline bool
	if err := m.rollbackTx(canceledCtx, func(rbCtx context.Context) error {
		rbErr = rbCtx.Err()
		_, hasDeadline = rbCtx.Deadline()
		return nil
	}); err != nil {
		t.Fatalf("rollbackTx returned error: %v", err)
	}
	if rbErr != nil {
		t.Fatalf("rollbackTx ctx should be uncanceled, got %v", rbErr)
	}
	if !hasDeadline {
		t.Fatal("rollbackTx ctx should carry a timeout deadline")
	}
	if !errors.Is(canceledCtx.Err(), context.Canceled) {
		t.Fatalf("expected caller ctx to remain canceled, got %v", canceledCtx.Err())
	}
}
