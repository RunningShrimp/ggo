package etcdregistry

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
)

type memoryEntry struct {
	val string
	id  clientv3.LeaseID
}

// In-memory etcd SDK double with controllable stream loss and failed lease grants.
type memoryEtcd struct {
	clientv3.KV
	clientv3.Lease
	clientv3.Watcher
	mu             sync.Mutex
	rev            int64
	key, value     string
	entries        map[string]memoryEntry
	extraKvs       []*mvccpb.KeyValue
	id             clientv3.LeaseID
	renew          chan *clientv3.LeaseKeepAliveResponse
	watch          chan clientv3.WatchResponse
	watchRev       int64
	watchCalls     int
	offline        bool
	lastRevokeErr  error
	lastRevokeDead bool
}

func (m *memoryEtcd) Close() error { return nil }
func (m *memoryEtcd) Get(ctx context.Context, key string, opts ...clientv3.OpOption) (*clientv3.GetResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := &clientv3.GetResponse{Header: &pb.ResponseHeader{Revision: m.rev}}
	if clientv3.OpGet(key, opts...).IsOptsWithPrefix() {
		for k, entry := range m.entries {
			if !strings.HasPrefix(k, key) {
				continue
			}
			val := entry.val
			if k == m.key {
				if m.value == "" {
					continue
				}
				val = m.value
			}
			out.Kvs = append(out.Kvs, &mvccpb.KeyValue{Key: []byte(k), Value: []byte(val)})
		}
		for _, kv := range m.extraKvs {
			if strings.HasPrefix(string(kv.Key), key) {
				out.Kvs = append(out.Kvs, kv)
			}
		}
	}
	return out, nil
}
func (m *memoryEtcd) Grant(_ context.Context, ttl int64) (*clientv3.LeaseGrantResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.offline {
		return nil, errors.New("lease unavailable")
	}
	m.id++
	return &clientv3.LeaseGrantResponse{ID: m.id, TTL: ttl}, nil
}
func (m *memoryEtcd) Put(_ context.Context, key, val string, opts ...clientv3.OpOption) (*clientv3.PutResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(opts) == 0 {
		return nil, errors.New("no lease attached")
	}
	if m.entries == nil {
		m.entries = make(map[string]memoryEntry)
	}
	op := clientv3.OpPut(key, val, opts...)
	leaseID := m.id
	if field := reflect.ValueOf(op).FieldByName("leaseID"); field.IsValid() && field.Int() != 0 {
		leaseID = clientv3.LeaseID(field.Int())
	}
	m.entries[key] = memoryEntry{val: val, id: leaseID}
	m.key, m.value = key, val
	m.rev++
	if m.watch != nil {
		m.watch <- clientv3.WatchResponse{Header: &pb.ResponseHeader{Revision: m.rev}}
	}
	return &clientv3.PutResponse{}, nil
}
func (m *memoryEtcd) Delete(ctx context.Context, key string, _ ...clientv3.OpOption) (*clientv3.DeleteResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.entries[key]; ok {
		delete(m.entries, key)
		if key == m.key {
			m.value = ""
		}
		m.rev++
		if m.watch != nil {
			m.watch <- clientv3.WatchResponse{Header: &pb.ResponseHeader{Revision: m.rev}}
		}
		return &clientv3.DeleteResponse{Deleted: 1}, nil
	}
	return &clientv3.DeleteResponse{Deleted: 0}, nil
}
func (m *memoryEtcd) KeepAlive(_ context.Context, _ clientv3.LeaseID) (<-chan *clientv3.LeaseKeepAliveResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.renew = make(chan *clientv3.LeaseKeepAliveResponse)
	return m.renew, nil
}
func (m *memoryEtcd) Revoke(ctx context.Context, id clientv3.LeaseID) (*clientv3.LeaseRevokeResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastRevokeErr = ctx.Err()
	_, m.lastRevokeDead = ctx.Deadline()
	changed := false
	for k, entry := range m.entries {
		if entry.id == id {
			delete(m.entries, k)
			changed = true
		}
	}
	if id == m.id {
		m.value = ""
		changed = true
	}
	if changed {
		m.rev++
		if m.watch != nil {
			m.watch <- clientv3.WatchResponse{Header: &pb.ResponseHeader{Revision: m.rev}}
		}
	}
	return &clientv3.LeaseRevokeResponse{}, nil
}
func (m *memoryEtcd) Watch(_ context.Context, key string, opts ...clientv3.OpOption) clientv3.WatchChan {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.watchCalls++
	m.watch = make(chan clientv3.WatchResponse, 4)
	m.watchRev = clientv3.OpGet(key, opts...).Rev()
	if m.watchRev <= m.rev {
		m.watch <- clientv3.WatchResponse{Header: &pb.ResponseHeader{Revision: m.rev}}
	}
	return m.watch
}

func testRegistry(t *testing.T) (*Registry, *memoryEtcd) {
	t.Helper()
	m := &memoryEtcd{rev: 41}
	cl := clientv3.NewCtxClient(context.Background())
	cl.KV, cl.Lease, cl.Watcher = m, m, m
	r, err := New(WithClient(cl), WithNamespace("east"), WithLeaseTTL(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if r.Client() != cl {
		t.Fatal("injected client not exposed")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := r.OnStop(ctx); err != nil {
			t.Error(err)
		}
		if cl.Ctx().Err() != nil {
			t.Error("borrowed client closed")
		}
		// NewCtxClient has no gRPC connection. Close returns its canceled context error.
		if err := cl.Close(); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	return r, m
}
func TestRegistryDiscovery(t *testing.T) {
	spitest.TestRegistryDiscovery(t, func(t *testing.T) (spi.Registry, spi.Discovery) { r, _ := testRegistry(t); return r, r })
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component { r, _ := testRegistry(t); return r })
}
func TestEtcdRegistryKeepAliveRecovery(t *testing.T) {
	r, m := testRegistry(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	inst := spi.ServiceInstance{Name: "orders", ID: "one", Namespace: "east", Weight: 2, Version: "v1", Cluster: "az1", Group: "g", Ephemeral: true, Endpoints: []string{"http://a:80", "grpc://a:90"}, Metadata: map[string]string{"endpoint.grpc.zone": "blue"}}
	if err := r.Register(ctx, inst); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if m.key != "/ggo/services/east/orders/one" {
		t.Errorf("key %s", m.key)
	}
	m.offline = true
	m.value = ""
	close(m.renew)
	m.mu.Unlock()
	for r.Health(ctx) == nil {
		if ctx.Err() != nil {
			t.Fatal("expired lease reported healthy")
		}
		time.Sleep(5 * time.Millisecond)
	}
	m.mu.Lock()
	m.offline = false
	m.mu.Unlock()
	for {
		rows, err := r.Instances(ctx, inst.Name)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 1 && r.Health(ctx) == nil {
			if !reflect.DeepEqual(rows[0], inst) {
				t.Fatalf("lost metadata %+v", rows)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal("lease not restored")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := r.Deregister(ctx, inst); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.id < 2 || m.value != "" {
		t.Fatalf("lease=%d value=%q", m.id, m.value)
	}
}

func TestEtcdWatchRevisionAndStop(t *testing.T) {
	r, m := testRegistry(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	w, err := r.Watch(ctx, "orders")
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := w.Next(); err != nil || len(rows) != 0 {
		t.Fatalf("initial snapshot %+v %v", rows, err)
	}
	inst := spi.ServiceInstance{Name: "orders", ID: "one", Endpoints: []string{"http://a:80"}}
	if err := r.Register(ctx, inst); err != nil {
		t.Fatal(err)
	}
	rows, err := w.Next()
	if err != nil || len(rows) != 1 || rows[0].ID != "one" {
		t.Fatalf("missed update: %+v %v", rows, err)
	}
	m.mu.Lock()
	rev := m.watchRev
	m.mu.Unlock()
	if rev != 42 {
		t.Fatalf("Watch start revision %d want 42", rev)
	}
	if err := w.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Next(); err == nil {
		t.Fatal("Next after Stop succeeded")
	}
}
func TestEtcdOptionsAndKeys(t *testing.T) {
	for _, opt := range []Option{nil, WithName(""), WithNamespace("../escape"), WithEndpoints(""), WithClient(nil), WithLeaseTTL(time.Second), WithInitTimeout(0), WithLogger(nil)} {
		if _, err := New(WithEndpoints("localhost:2379"), opt); err == nil {
			t.Fatal("accepted invalid option")
		}
	}
	r, _ := testRegistry(t)
	if _, err := r.Instances(t.Context(), "other/svc"); err == nil {
		t.Fatal("invalid service accepted")
	}
	if err := r.Register(t.Context(), spi.ServiceInstance{Name: "svc", ID: "a/b", Endpoints: []string{"http://a:80"}}); err == nil {
		t.Fatal("invalid id accepted")
	}
}

func TestEtcdRegisterKeepAliveOutlivesCallerContext(t *testing.T) {
	r, m := testRegistry(t)
	regCtx, cancel := context.WithCancel(t.Context())
	inst := spi.ServiceInstance{Name: "orders", ID: "one", Endpoints: []string{"http://a:80"}}
	if err := r.Register(regCtx, inst); err != nil {
		t.Fatal(err)
	}
	cancel()
	time.Sleep(30 * time.Millisecond)
	rows, err := r.Instances(t.Context(), "orders")
	if err != nil || len(rows) != 1 {
		t.Fatalf("keepalive stopped when Register ctx canceled: rows=%+v err=%v", rows, err)
	}
	m.mu.Lock()
	val := m.value
	m.mu.Unlock()
	if val == "" {
		t.Fatal("lease revoked after Register ctx canceled")
	}
}

func TestNewRequiresClientOrEndpoints(t *testing.T) {
	if _, err := New(); err == nil {
		t.Fatal("expected New() without client or endpoints to fail")
	}
}

func TestEtcdReadSkipsMalformedAndInconsistentEntries(t *testing.T) {
	r, m := testRegistry(t)
	inst := spi.ServiceInstance{Name: "orders", ID: "good", Endpoints: []string{"http://a:80"}}
	if err := r.Register(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.extraKvs = []*mvccpb.KeyValue{
		{Key: []byte("/ggo/services/east/orders/bad-json"), Value: []byte("{not-json")},
		{Key: []byte("/ggo/services/east/orders/wrong-id"), Value: []byte(`{"name":"orders","id":"other","endpoints":["http://b:80"]}`)},
	}
	m.mu.Unlock()
	rows, err := r.Instances(t.Context(), "orders")
	if err != nil {
		t.Fatalf("expected malformed entries skipped, got error: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != "good" {
		t.Fatalf("expected only valid instance, got %+v", rows)
	}
}

func TestEtcdWatchReusesPersistentStreamAndDetachesOnCancel(t *testing.T) {
	r, m := testRegistry(t)
	wCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w, err := r.Watch(wCtx, "orders")
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := w.Next(); err != nil || len(rows) != 0 {
		t.Fatalf("initial: %+v %v", rows, err)
	}
	inst := spi.ServiceInstance{Name: "orders", ID: "one", Endpoints: []string{"http://a:80"}}
	if err := r.Register(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
	if rows, err := w.Next(); err != nil || len(rows) != 1 {
		t.Fatalf("after register: %+v %v", rows, err)
	}
	if err := r.Deregister(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
	if rows, err := w.Next(); err != nil || len(rows) != 0 {
		t.Fatalf("after deregister: %+v %v", rows, err)
	}
	m.mu.Lock()
	calls := m.watchCalls
	m.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected single persistent watch stream, got %d Watch calls", calls)
	}

	// Cancel caller ctx without calling Stop(): lifeStop must detach automatically.
	cancel()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		wt := w.(*watcher)
		wt.stopMu.Lock()
		stopped := wt.lifeStop != nil && !wt.lifeStop()
		wt.stopMu.Unlock()
		if stopped {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("r.life AfterFunc callback was not detached when caller ctx canceled")
}

func TestEtcdRevokeUsesDetachedBoundedContext(t *testing.T) {
	r, m := testRegistry(t)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.revoke(canceled, 99); err != nil {
		t.Fatalf("revoke failed: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastRevokeErr != nil || !m.lastRevokeDead {
		t.Fatalf("expected detached bounded revoke ctx, got err=%v hasDeadline=%v", m.lastRevokeErr, m.lastRevokeDead)
	}
}

func TestEtcdNilContextRejected(t *testing.T) {
	r, _ := testRegistry(t)
	var nilCtx context.Context
	inst := spi.ServiceInstance{Name: "orders", ID: "one", Endpoints: []string{"http://a:80"}}
	if err := r.Health(nilCtx); err == nil {
		t.Fatal("Health accepted nil context")
	}
	if err := r.Register(nilCtx, inst); err == nil {
		t.Fatal("Register accepted nil context")
	}
	if err := r.Deregister(nilCtx, inst); err == nil {
		t.Fatal("Deregister accepted nil context")
	}
	if _, err := r.Instances(nilCtx, "orders"); err == nil {
		t.Fatal("Instances accepted nil context")
	}
	if _, err := r.Watch(nilCtx, "orders"); err == nil {
		t.Fatal("Watch accepted nil context")
	}
	if err := r.OnStart(nilCtx); err == nil {
		t.Fatal("OnStart accepted nil context")
	}
	if err := r.OnStop(nilCtx); err == nil {
		t.Fatal("OnStop accepted nil context")
	}
}

func TestEtcdDeregisterUnownedKeyDeletesStaleEntry(t *testing.T) {
	r, m := testRegistry(t)
	staleKey := "/ggo/services/east/orders/stale-1"
	m.mu.Lock()
	m.entries = map[string]memoryEntry{
		staleKey: {val: `{"name":"orders","id":"stale-1","endpoints":["http://a:80"]}`, id: 77},
	}
	m.mu.Unlock()
	if err := r.Deregister(t.Context(), spi.ServiceInstance{Name: "orders", ID: "stale-1"}); err != nil {
		t.Fatalf("Deregister stale key failed: %v", err)
	}
	m.mu.Lock()
	_, exists := m.entries[staleKey]
	m.mu.Unlock()
	if exists {
		t.Fatal("expected unowned stale key deleted by Deregister")
	}
}
