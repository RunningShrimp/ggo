package grpctest_test

import (
	"context"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/contrib/transport/grpc/grpctest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	pb "google.golang.org/grpc/health/grpc_health_v1"
)

func TestDistributedTestkit_Bufconn(t *testing.T) {
	conn := grpctest.NewClient(t, func(s grpc.ServiceRegistrar) { pb.RegisterHealthServer(s, health.NewServer()) })
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	resp, err := pb.NewHealthClient(conn).Check(ctx, &pb.HealthCheckRequest{})
	if err != nil || resp.GetStatus() != pb.HealthCheckResponse_SERVING || conn.Target() != "passthrough:///bufnet" {
		t.Fatal(resp, err, conn.Target())
	}
}
