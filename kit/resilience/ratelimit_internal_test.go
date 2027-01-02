package resilience

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

func TestLocalLimiterGlobalCheckBeforeAllocAndBoundedEviction(t *testing.T) {
	limAny, err := NewLocalLimiter(
		WithShards(1),
		WithMaxKeys(1),
		WithGlobal(0.01, 1),
		WithKeyLimit(0.01, 1),
	)
	if err != nil {
		t.Fatal(err)
	}
	lim := limAny.(*localLimiter)
	if ok, _, err := lim.Allow(t.Context(), "g1"); err != nil || !ok {
		t.Fatalf("g1 failed: ok=%v err=%v", ok, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if ok, _, err := lim.Allow(canceled, "g1"); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Allow: ok=%v err=%v, want Canceled", ok, err)
	}
	// Global is depleted; spraying new keys must not evict g1 or allocate buckets.
	for i := range 50 {
		key := "spray-" + string(rune('a'+i%26)) + string(rune('0'+i))
		if ok, retry, err := lim.Allow(t.Context(), key); ok || err != nil || retry <= 0 {
			t.Fatalf("expected global rejection, got ok=%v retry=%v err=%v", ok, retry, err)
		}
	}
	lim.shards[0].mu.Lock()
	_, g1Present := lim.shards[0].keys["g1"]
	nKeys := len(lim.shards[0].keys)
	lim.shards[0].mu.Unlock()
	if !g1Present || nKeys != 1 {
		t.Fatalf("global rejection mutated shard: g1Present=%v nKeys=%d", g1Present, nKeys)
	}

	// Rotating cursor evicts a full bucket beyond the tail-16 budget within bounded steps.
	limAny2, err := NewLocalLimiter(WithShards(1), WithMaxKeys(60), WithKeyLimit(100, 1))
	if err != nil {
		t.Fatal(err)
	}
	lim2 := limAny2.(*localLimiter)
	s := &lim2.shards[0]
	now := time.Now()
	for i := range 60 {
		key := "k" + string(rune(i))
		tokens := 0.0
		if i == 40 {
			tokens = 1.0 // Full bucket positioned beyond first 32 entries from tail.
		}
		b := &bucket{key: key, tokens: tokens, rate: 0.0001, burst: 1, last: now}
		s.keys[key] = s.lru.PushFront(b)
	}
	// Call 1 scans tail 16 + cursor 16 (32 total); call 2 reaches index 40 (from tail, index 40 is 40th -> hits on call 2).
	var evicted bool
	for range 3 {
		if b, _ := s.evictOrAlloc("new-key", now); b != nil {
			evicted = true
			break
		}
	}
	if !evicted {
		t.Fatal("rotating eviction cursor failed to find full bucket beyond tail window")
	}

	// Tiny rate must clamp wait duration without overflowing int64 negative.
	if w := safeWaitDuration(1, math.SmallestNonzeroFloat64); w != math.MaxInt64 {
		t.Fatalf("tiny rate wait=%v, want MaxInt64", w)
	}
	if w := safeWaitDuration(1, 1e-300); w != math.MaxInt64 {
		t.Fatalf("1e-300 wait=%v, want MaxInt64", w)
	}

	// Accessing the element pointed to by evictCursor advances cursor to Prev before MoveToFront.
	limAny3, err := NewLocalLimiter(WithShards(1), WithMaxKeys(3), WithKeyLimit(100, 1))
	if err != nil {
		t.Fatal(err)
	}
	s3 := &limAny3.(*localLimiter).shards[0]
	for _, k := range []string{"front", "mid", "back"} {
		s3.keys[k] = s3.lru.PushBack(&bucket{key: k, tokens: 1, rate: 1, burst: 1, last: now})
	}
	s3.evictCursor = s3.keys["mid"]
	if ok, _, err := limAny3.Allow(t.Context(), "mid"); err != nil || !ok {
		t.Fatalf("mid Allow failed: ok=%v err=%v", ok, err)
	}
	if s3.evictCursor != s3.keys["front"] {
		t.Fatalf("evictCursor did not advance to Prev before MoveToFront: got %v, want %v", s3.evictCursor, s3.keys["front"])
	}
}
