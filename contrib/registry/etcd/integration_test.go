//go:build integration

package etcdregistry

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	clientv3 "go.etcd.io/etcd/client/v3"
)

func TestEtcdLiveRegistry(t *testing.T) {
	endpoint := os.Getenv("GGO_ETCD_ENDPOINT")
	if endpoint == "" {
		endpoint = "http://127.0.0.1:2379"
	}
	ns := fmt.Sprintf("drill-%d", time.Now().UnixNano())
	r, err := New(WithClientConfig(clientv3.Config{Endpoints: []string{endpoint}}), WithLeaseTTL(2*time.Second), WithNamespace(ns))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.OnStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := r.OnStop(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	spitest.TestRegistryDiscovery(t, func(*testing.T) (spi.Registry, spi.Discovery) { return r, r })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	inst := spi.ServiceInstance{Name: "orders", ID: "a", Endpoints: []string{"http://127.0.0.1:8080"}}
	if err := r.Register(ctx, inst); err != nil {
		t.Fatal(err)
	}
	lease := func() clientv3.LeaseID {
		rows, err := r.Client().Get(ctx, "/ggo/services/"+ns+"/orders/a")
		if err != nil {
			t.Fatal(err)
		}
		if len(rows.Kvs) != 1 {
			return clientv3.NoLease
		}
		return clientv3.LeaseID(rows.Kvs[0].Lease)
	}
	old := lease()
	if old == clientv3.NoLease {
		t.Fatal("Put missing lease")
	}
	if _, err := r.Client().Revoke(ctx, old); err != nil {
		t.Fatal(err)
	}
	for {
		next := lease()
		if next != clientv3.NoLease && next != old {
			t.Logf("lease restored %d -> %d", old, next)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := r.Deregister(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if lease() != clientv3.NoLease {
		t.Fatal("registration survived deregistration")
	}
}
