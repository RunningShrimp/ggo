package obs

import (
	"cmp"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

type SpanRecord struct {
	TraceID      string         `json:"trace_id"`
	SpanID       string         `json:"span_id"`
	ParentSpanID string         `json:"parent_span_id,omitempty"`
	Service      string         `json:"service,omitempty"`
	Name         string         `json:"name"`
	Kind         string         `json:"kind,omitempty"`
	Route        string         `json:"route,omitempty"`
	StatusCode   int            `json:"status_code,omitempty"` // HTTP/RPC 业务状态码
	Error        bool           `json:"error,omitempty"`
	StatusMsg    string         `json:"status_msg,omitempty"`
	StartTime    time.Time      `json:"start_time"`
	DurationMs   float64        `json:"duration_ms"`
	Attributes   map[string]any `json:"attributes,omitempty"`
}

type TraceQuery struct {
	TraceID      string
	Route        string
	StatusGTE    int
	MinLatencyMs float64
	Limit        int // 0 -> 默认 50；上限 200
}

type TraceQueryResult struct {
	Total   int          `json:"total"`
	Dropped uint64       `json:"dropped"`
	Spans   []SpanRecord `json:"spans"`
}

type TraceBufferOption func(*traceBufferCfg) error

type traceBufferCfg struct {
	count, limit int
	ttl          time.Duration
	keys         []string
}

func WithTraceBufferMaxSpans(n int) TraceBufferOption {
	return contract.CheckedOption(n > 0, "obs: invalid span count", func(c *traceBufferCfg) { c.count = n })
}
func WithTraceBufferMaxBytes(n int) TraceBufferOption {
	return contract.CheckedOption(n > 0, "obs: invalid byte limit", func(c *traceBufferCfg) { c.limit = n })
}
func WithTraceBufferTTL(d time.Duration) TraceBufferOption {
	return contract.CheckedOption(d > 0, "obs: invalid TTL", func(c *traceBufferCfg) { c.ttl = d })
}
func WithTraceBufferSensitiveKeys(keys ...string) TraceBufferOption {
	return contract.CheckedOption(true, "", func(c *traceBufferCfg) { c.keys = append(c.keys, keys...) })
}

type traceSlot struct {
	at  time.Time
	raw []byte
}
type TraceBuffer struct {
	traceBufferCfg
	mu                sync.RWMutex
	slots             []traceSlot
	head, size, bytes int
	droppedCount      uint64
}

func NewTraceBuffer(opts ...TraceBufferOption) (*TraceBuffer, error) {
	b := &TraceBuffer{traceBufferCfg: traceBufferCfg{count: 4096, limit: 16 << 20, ttl: 5 * time.Minute}}
	if err := contract.ApplyOptions(&b.traceBufferCfg, opts, "obs: nil trace option"); err != nil {
		return nil, err
	}
	b.slots = make([]traceSlot, min(b.count, b.limit))
	return b, nil
}

// evict removes expired slots and reserves space for the next insertion.
func (b *TraceBuffer) evict(now time.Time, need int) {
	for b.size > 0 && (now.Sub(b.slots[b.head].at) >= b.ttl || need > 0 && (b.size == len(b.slots) || need > b.limit-b.bytes)) {
		b.bytes -= len(b.slots[b.head].raw)
		b.slots[b.head] = traceSlot{}
		b.head = (b.head + 1) % len(b.slots)
		b.size--
		b.droppedCount++
	}
}

// Record stores bounded scalar attributes without calling application marshalers.
func (b *TraceBuffer) Record(rec SpanRecord) {
	attrs := rec.Attributes
	rec.Attributes = map[string]any{}
	for k, v := range attrs {
		if len(rec.Attributes) == 32 {
			break
		}
		if len(k) > 512 || isSensitiveVal(k) {
			continue
		}
		switch x := v.(type) {
		case string:
			if len(x) > 512 {
				v = "[REDACTED]"
			}
		case bool, int, int32, int64, uint, uint64, float32, float64:
		default:
			v = "[REDACTED]"
		}
		rec.Attributes[k] = scrubAny(k, v, b.keys, nil)
	}
	var raw []byte
	if len(rec.Name)+len(rec.Service)+len(rec.Kind)+len(rec.Route)+len(rec.SpanID)+len(rec.ParentSpanID)+len(rec.TraceID) <= b.limit {
		for key, value := range map[string]*string{"span.name": &rec.Name, "service.name": &rec.Service, "http.route": &rec.Route, "rpc.method": &rec.Route,
			"status_msg": &rec.StatusMsg, "kind": &rec.Kind, "span_id": &rec.SpanID, "parent_span_id": &rec.ParentSpanID, "trace_id": &rec.TraceID} {
			if len(*value) > 512 || isSensitiveVal(*value) || *value != "" && len(b.keys) > 0 && isSensitive(key, b.keys) {
				*value = "[REDACTED]"
			}
		}
		raw, _ = json.Marshal(rec)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(raw) == 0 || len(raw) > b.limit {
		b.droppedCount++
		return
	}
	now := time.Now()
	b.evict(now, len(raw))
	b.slots[(b.head+b.size)%len(b.slots)] = traceSlot{now, raw}
	b.bytes += len(raw)
	b.size++
}
func (b *TraceBuffer) Query(q TraceQuery) TraceQueryResult {
	b.mu.Lock()
	b.evict(time.Now(), 0)
	out := TraceQueryResult{Spans: []SpanRecord{}, Dropped: b.droppedCount}
	snapshot := make([][]byte, b.size)
	for i := range snapshot {
		snapshot[i] = b.slots[(b.head+b.size-1-i)%len(b.slots)].raw
	}
	b.mu.Unlock()
	for _, raw := range snapshot {
		var r SpanRecord
		if json.Unmarshal(raw, &r) != nil || q.TraceID != "" && q.TraceID != r.TraceID || q.Route != "" && q.Route != r.Route || r.StatusCode < q.StatusGTE || r.DurationMs < q.MinLatencyMs {
			continue
		}
		out.Total++
		if len(out.Spans) < min(cmp.Or(q.Limit, 50), 200) {
			out.Spans = append(out.Spans, r)
		}
	}
	return out
}
func (b *TraceBuffer) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != "GET" {
			w.Header().Set("Allow", "GET")
			http.Error(w, "GET required", http.StatusMethodNotAllowed)
			return
		}
		v := r.URL.Query()
		q := TraceQuery{TraceID: v.Get("trace_id"), Route: v.Get("route")}
		q.Limit, _ = strconv.Atoi(v.Get("limit"))
		q.StatusGTE, _ = strconv.Atoi(v.Get("status_gte"))
		q.MinLatencyMs, _ = strconv.ParseFloat(v.Get("min_latency_ms"), 64)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(b.Query(q))
	})
}
