package host_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
)

func TestHostWorkerDrainDoesNotWaitForShutdownTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := new(eventLog)
	c, err := host.NewFuncComponent(host.WithFuncName("db"), host.WithOnStart(func(context.Context) error { log.add("start"); return nil }), host.WithOnStop(func(context.Context) error { log.add("stop"); return nil }), host.WithHealth(func(context.Context) error { log.add("probe"); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	w, err := host.NewWorkerTransport(host.WithWorkerName("poller"), host.WithWorkerRun(func(ctx context.Context, stop <-chan struct{}) error {
		close(started)
		select {
		case <-stop:
			log.add("drain")
			return ctx.Err()
		case <-ctx.Done():
			return errors.New("worker canceled before drain")
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	h, err := host.New(host.WithSuite(host.Suite{host.WithComponents(c), host.WithTransports(w), host.WithShutdownTimeout(time.Second)}))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("worker never started")
	}
	deadline := time.Now().Add(time.Second)
	for !h.Ready() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !h.Ready() {
		t.Fatal("host never became ready")
	}
	cancel()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("drain stalled")
	}
	got := log.snapshot()
	if len(got) != 4 || got[0] != "start" || got[1] != "probe" || got[2] != "drain" || got[3] != "stop" {
		t.Fatalf("order %v", got)
	}
}
func TestWorkerRollbackPanicAndOptions(t *testing.T) {
	if _, err := host.New(host.WithSuite(host.Suite{nil})); err == nil {
		t.Fatal("nil option")
	}
	if _, err := host.NewFuncComponent(host.WithFuncName("a"), host.WithOnStart(nil)); err == nil {
		t.Fatal("nil hook")
	}
	if _, err := host.NewWorkerTransport(host.WithWorkerName("a")); err == nil {
		t.Fatal("missing run")
	}
	run := host.WithWorkerRun(func(context.Context, <-chan struct{}) error { panic("test") })
	if _, err := host.NewWorkerTransport(host.WithWorkerName("a"), run, host.WithDrainTimeout(0)); err == nil {
		t.Fatal("zero timeout")
	}
	for _, serve := range []bool{false, true} {
		w, err := host.NewWorkerTransport(host.WithWorkerName("a"), run)
		if err != nil {
			t.Fatal(err)
		}
		if serve && w.Serve(t.Context()) == nil {
			t.Fatal("panic swallowed")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		err = w.Drain(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
	}
}
