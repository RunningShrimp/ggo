package data

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// TestRollbackUsesWithoutCancel deterministically proves rollbackTx detaches
// caller cancellation via context.WithoutCancel(ctx) and waits for slow rollback
// ops to complete, alongside a negative control showing raw canceled ctx aborts.
func TestRollbackUsesWithoutCancel(t *testing.T) {
	m := &sqlTxManager{timeout: 2 * time.Second}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	// Positive: rollbackTx must wait for op to complete despite canceledCtx.
	var done atomic.Bool
	if err := m.rollbackTx(canceledCtx, func() error {
		time.Sleep(30 * time.Millisecond)
		done.Store(true)
		return nil
	}); err != nil {
		t.Fatalf("rollbackTx with canceled ctx returned error: %v", err)
	}
	if !done.Load() {
		t.Fatal("rollbackTx returned before slow rollback op completed")
	}

	// Negative control: raw canceled ctx in withTimeout aborts immediately.
	var ctrlDone atomic.Bool
	ctrlCh := make(chan struct{})
	ctrlErr := withTimeout(canceledCtx, 2*time.Second, func() error {
		defer close(ctrlCh)
		time.Sleep(30 * time.Millisecond)
		ctrlDone.Store(true)
		return nil
	})
	ctrlDoneOnReturn := ctrlDone.Load()
	<-ctrlCh
	if !errors.Is(ctrlErr, context.Canceled) {
		t.Fatalf("negative control: want context.Canceled, got %v", ctrlErr)
	}
	if ctrlDoneOnReturn {
		t.Fatal("negative control: expected raw canceled ctx to return before op finished")
	}
}
