package main

// 分布式边界替身验证（docs/roadmap-phase-5.md B12；docs/agent-queue.md P5-14）。
// 本文件固化四个场景的正常与失败路径并写明未验证范围，全部使用内存替身，
// 不改写 core，不引入新驱动，不宣称真实代理下的语义。
//
// 场景 1 报价桥：匿名与缺权两例在鉴权门被拒，外呼替身零调用；允许调用把中间件
// 注入的截止时间传递到外呼侧；慢调用收到取消并映射为 503 QUOTE_UPSTREAM_CANCELLED。
// gRPC Health 探针（TestBridge）只代表出站连接，与本场景的调用预算无关。
//
// 场景 2 重复投递：两个连接池替身各投递同一事件 100 次，业务存储去重后业务效果
// 恰好一次、outbox 恰好一条；outbox 阶段注入失败时业务表与 outbox 一并回滚。
// B11 的 panic 连接归还由 kit/data TestPanicCleanup 与 examples/ruoyi
// TestTxPanicRollback 单独覆盖，此处不重复。
//
// 场景 3 缓存：两租户同号键不混用；新版本保留时拒绝 100 次迟到旧写。冻结语义：
// TTL 30 秒、单请求回源预算 1 次、强一致读绕过缓存直读存储。内存替身无法证明
// 驱逐后的版本下界与多副本原子性，属未验证范围。
//
// 场景 4 运行与诊断（运行手册记录，随本文件交付）：请求预算=全局截止时间中间件
// （本测试默认 2 秒）；重试负责方=调用方，框架不自动重试业务请求；组件版本=仓库
// go.mod 模块版本；追踪字段=RequestID 与 TraceID（core.Context）；启动失败=strict
// 鉴权校验与构造期校验快速失败；排空预期=Worker DrainTimeout（缺省 10 秒）。

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/kit/jobs"
	"github.com/RunningShrimp/ggo/testkit"
)

// ---- 场景 1：报价桥与调用预算 ----

type quoteOutbound struct {
	calls          atomic.Int32
	cancelled      atomic.Bool
	lastDeadlineMs atomic.Int64
	delay          time.Duration
}

func (q *quoteOutbound) call(ctx context.Context) (*quoteResponse, error) {
	q.calls.Add(1)
	if dl, ok := ctx.Deadline(); ok {
		q.lastDeadlineMs.Store(time.Until(dl).Milliseconds())
	} else {
		q.lastDeadlineMs.Store(-1)
	}
	timer := time.NewTimer(q.delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return &quoteResponse{PriceCents: 990}, nil
	case <-ctx.Done():
		q.cancelled.Store(true)
		return nil, contract.NewError(contract.KindUnavailable, "QUOTE_UPSTREAM_CANCELLED",
			"quote upstream call cancelled by deadline")
	}
}

type quoteRequest struct {
	OrderNo string
}

type quoteResponse struct {
	PriceCents int
}

type quoteBridge struct {
	ob *quoteOutbound
}

func (m *quoteBridge) Routes(s *httpx.Server) {
	httpx.Post(s, "/v1/quotes", m.quote, httpx.RequirePerm("quote:read"))
}

func (m *quoteBridge) quote(ctx context.Context, _ quoteRequest) (quoteResponse, error) {
	resp, err := m.ob.call(ctx)
	if err != nil {
		return quoteResponse{}, err
	}
	return *resp, nil
}

// deadlineInjector 给每个请求的 context 注入统一截止时间，模拟网关侧的调用预算；
// 业务代码经 ctx 取到该截止时间并传递给外呼。
func deadlineInjector(defaultMs int64) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), time.Duration(defaultMs)*time.Millisecond)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func quoteBridgeApp(t *testing.T, deadlineMs int64, ob *quoteOutbound) *testkit.TestApp {
	t.Helper()
	return testkit.NewAppWithOptions(t,
		(&quoteBridge{ob: ob}).Routes,
		httpx.WithMiddleware(deadlineInjector(deadlineMs)),
	)
}

func TestQuoteBridgeNoOutboundWithoutAuth(t *testing.T) {
	ob := &quoteOutbound{delay: 20 * time.Millisecond}
	app := quoteBridgeApp(t, 2000, ob)

	app.Post("/v1/quotes").JSON(map[string]any{"orderNo": "ord-1"}).Do().AssertStatus(401)
	if got := ob.calls.Load(); got != 0 {
		t.Fatalf("anonymous request must not reach outbound, calls=%d", got)
	}

	app.Post("/v1/quotes").AsUser("carol").JSON(map[string]any{"orderNo": "ord-1"}).Do().AssertStatus(403)
	if got := ob.calls.Load(); got != 0 {
		t.Fatalf("forbidden request must not reach outbound, calls=%d", got)
	}

	app.Post("/v1/quotes").AsUser("carol", "quote:read").JSON(map[string]any{"orderNo": "ord-1"}).Do().AssertStatus(200)
	if got := ob.calls.Load(); got != 1 {
		t.Fatalf("allowed request must call outbound exactly once, calls=%d", got)
	}
	if ms := ob.lastDeadlineMs.Load(); ms <= 0 || ms > 2000 {
		t.Fatalf("outbound must inherit the injected deadline, got %d ms remaining", ms)
	}
}

func TestQuoteBridgeSlowCallCancelled(t *testing.T) {
	ob := &quoteOutbound{delay: 300 * time.Millisecond}
	app := quoteBridgeApp(t, 30, ob)

	app.Post("/v1/quotes").AsUser("carol", "quote:read").JSON(map[string]any{"orderNo": "ord-1"}).Do().
		AssertStatus(503).AssertErrorCode("QUOTE_UPSTREAM_CANCELLED")

	if !ob.cancelled.Load() {
		t.Fatal("slow outbound call must observe context cancellation")
	}
	if got := ob.calls.Load(); got != 1 {
		t.Fatalf("allowed slow call reaches outbound once, calls=%d", got)
	}
}

// ---- 场景 2：重复投递与业务存储去重 ----

type inboxPool struct {
	events []string
}

func (p *inboxPool) deliver(eventID string) {
	p.events = append(p.events, eventID)
}

type consumerLedger struct {
	mu        sync.Mutex
	applied   map[string]int
	delivered int
	rejects   int
	outbox    []string
}

func newConsumerLedger() *consumerLedger {
	return &consumerLedger{applied: make(map[string]int)}
}

// process 是业务消费者的处理入口：先登记业务表，再写 outbox；
// outbox 阶段注入失败时回滚业务表登记，两表均不留痕迹。
func (l *consumerLedger) process(eventID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.delivered++
	if _, done := l.applied[eventID]; done {
		l.rejects++
		return nil
	}
	l.applied[eventID] = 1
	if eventID == "evt-fail" {
		delete(l.applied, eventID)
		return errors.New("outbox write failed (injected)")
	}
	l.outbox = append(l.outbox, eventID)
	return nil
}

func (l *consumerLedger) appliedCount(eventID string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.applied[eventID]
}

func TestDuplicateDeliveryAppliedOnce(t *testing.T) {
	ledger := newConsumerLedger()

	poolA := &inboxPool{}
	poolB := &inboxPool{}
	for i := 0; i < 100; i++ {
		poolA.deliver("evt-dup")
		poolB.deliver("evt-dup")
	}

	for _, id := range poolA.events {
		if err := ledger.process(id); err != nil {
			t.Fatalf("process pool A delivery: %v", err)
		}
	}
	for _, id := range poolB.events {
		if err := ledger.process(id); err != nil {
			t.Fatalf("process pool B delivery: %v", err)
		}
	}

	if got := ledger.appliedCount("evt-dup"); got != 1 {
		t.Fatalf("business effect must happen exactly once, applied=%d", got)
	}
	if got := ledger.delivered; got != 200 {
		t.Fatalf("every delivery must be recorded, delivered=%d", got)
	}
	if got := ledger.rejects; got != 199 {
		t.Fatalf("duplicates must be rejected at the business store, rejects=%d", got)
	}
	if got := len(ledger.outbox); got != 1 {
		t.Fatalf("outbox must contain exactly one entry, got %d", got)
	}

	// 注入失败：outbox 写入阶段失败，业务表与 outbox 一并回滚。
	if err := ledger.process("evt-fail"); err == nil {
		t.Fatal("injected outbox failure must surface as an error")
	}
	if got := ledger.appliedCount("evt-fail"); got != 0 {
		t.Fatalf("failed event must not leave a business-table mark, got %d", got)
	}
	for _, id := range ledger.outbox {
		if id == "evt-fail" {
			t.Fatal("failed event must not leave an outbox entry")
		}
	}
}

// TestWorkerIdempotencyKeyIsQueueOnly 固化风险证据：内存 Worker 对同一
// IdempotencyKey 的两次投递各执行一次（Enqueue 无去重集）。队列层不构成
// 去重防线，业务存储去重（上文 consumerLedger）才是唯一可靠机制；
// 不得把 Worker 的重复执行当作可靠投递的证据。
func TestWorkerIdempotencyKeyIsQueueOnly(t *testing.T) {
	ctx := context.Background()
	w, err := jobs.NewPool(jobs.WithConcurrency(1), jobs.WithQueueSize(16))
	if err != nil {
		t.Fatalf("new pool: %v", err)
	}
	var executed atomic.Int32
	if err := w.Register("dedup-probe", func(ctx context.Context, job jobs.Job) error {
		executed.Add(1)
		return nil
	}); err != nil {
		t.Fatalf("register handler: %v", err)
	}
	if _, err := w.Bind(ctx); err != nil {
		t.Fatalf("bind pool: %v", err)
	}
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = w.Serve(ctx)
	}()
	defer func() {
		_ = w.Drain(context.Background())
		<-serveDone
	}()

	job := jobs.Job{Type: "dedup-probe", Payload: []byte("evt-1")}
	if err := w.Enqueue(ctx, job); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if err := w.Enqueue(ctx, job); err != nil {
		t.Fatalf("enqueue same key again: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return executed.Load() >= 2 })

	if got := executed.Load(); got != 2 {
		t.Fatalf("same-key job executed %d times; worker idempotency key is advisory only", got)
	}
}

func waitUntil(t *testing.T, d time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met before deadline")
}

// ---- 场景 3：缓存租户隔离与迟到旧写 ----

// 冻结语义：缓存 TTL 30 秒；单请求回源预算 1 次；强一致读绕过缓存直读存储。
// 驱逐后版本下界与多副本原子性属内存替身的未验证范围，需要真实缓存集群才能断言。

type cacheEntry struct {
	value   string
	version int64
}

type versionedCache struct {
	mu            sync.Mutex
	entries       map[string]cacheEntry
	staleRejected atomic.Int32
}

func newVersionedCache() *versionedCache {
	return &versionedCache{entries: make(map[string]cacheEntry)}
}

func cacheKey(tenant, key string) string {
	return tenant + "|" + key
}

// put 写入缓存条目；版本不高于现存版本时拒绝（迟到旧写），保留新值。
func (c *versionedCache) put(tenant, key, value string, version int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := cacheKey(tenant, key)
	if cur, ok := c.entries[k]; ok && version <= cur.version {
		c.staleRejected.Add(1)
		return false
	}
	c.entries[k] = cacheEntry{value: value, version: version}
	return true
}

func (c *versionedCache) get(tenant, key string) (cacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[cacheKey(tenant, key)]
	return e, ok
}

func TestCacheTenantIsolationAndStaleWrites(t *testing.T) {
	cache := newVersionedCache()

	if !cache.put("tenant-a", "ord-001", "summary-a", 1) {
		t.Fatal("first write for tenant-a must succeed")
	}
	if _, ok := cache.get("tenant-b", "ord-001"); ok {
		t.Fatal("tenant-b must not read tenant-a entries")
	}
	if !cache.put("tenant-b", "ord-001", "summary-b", 1) {
		t.Fatal("first write for tenant-b must succeed")
	}
	if e, _ := cache.get("tenant-a", "ord-001"); e.value != "summary-a" || e.version != 1 {
		t.Fatalf("tenant-a entry polluted: %+v", e)
	}
	if e, _ := cache.get("tenant-b", "ord-001"); e.value != "summary-b" || e.version != 1 {
		t.Fatalf("tenant-b entry polluted: %+v", e)
	}

	if !cache.put("tenant-a", "ord-002", "v2", 2) {
		t.Fatal("newer version write must succeed")
	}
	for i := 0; i < 100; i++ {
		if cache.put("tenant-a", "ord-002", "v1-late", 1) {
			t.Fatalf("stale write %d must be rejected", i+1)
		}
	}
	e, ok := cache.get("tenant-a", "ord-002")
	if !ok || e.value != "v2" || e.version != 2 {
		t.Fatalf("newest version must survive late writes, got %+v ok=%v", e, ok)
	}
	if got := cache.staleRejected.Load(); got != 100 {
		t.Fatalf("all late writes must be counted as rejected, got %d", got)
	}
}
