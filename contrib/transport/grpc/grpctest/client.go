// Package grpctest runs gRPC clients and servers entirely in memory.
package grpctest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// NewClient registers services before serving and joins Serve at cleanup.
func NewClient(t testing.TB, register func(grpc.ServiceRegistrar)) *grpc.ClientConn {
	t.Helper()
	s := grpc.NewServer()
	register(s)
	lis := bufconn.Listen(1 << 20)
	var wg sync.WaitGroup
	done := make(chan error, 1)
	wg.Go(func() {
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("grpc serve panic: %v", p)
			}
		}()
		done <- s.Serve(lis)
	})
	t.Cleanup(func() {
		s.Stop()
		_ = lis.Close()
		select {
		case err := <-done:
			wg.Wait()
			if err != nil && !errors.Is(err, grpc.ErrServerStopped) {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("gRPC server did not stop")
		}
	})
	dialer := func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }
	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(dialer),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	return conn
}
