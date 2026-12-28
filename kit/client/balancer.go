package client

import (
	"context"
	"errors"
	"maps"
	"math"
	"math/rand/v2"
	"sync"
	"time"
)

const (
	pruneEveryPicks     = 64
	pruneMinEntries     = 64
	maxBalancerServices = 256
	scoreIdleTTL        = 5 * time.Minute
)

// Balancer selects a target node from candidate endpoints and returns a DoneFunc
// to report call latency and outcome.
type Balancer interface {
	Name() string
	Pick(context.Context, []Node) (Node, DoneFunc, error)
}

type score struct {
	current  float64
	latency  float64
	pending  int
	lastSeen time.Time
}

type serviceScores struct {
	entries  map[string]*score
	picks    int
	lastUsed time.Time
}

type balancer struct {
	kind     string
	mu       sync.Mutex
	services map[string]*serviceScores
}

// NewP2CBalancer returns a power-of-two-choices balancer weighted by EWMA latency
// and in-flight requests, partitioned per service.
func NewP2CBalancer() Balancer {
	return &balancer{kind: "p2c", services: make(map[string]*serviceScores)}
}

// NewWRRBalancer returns a smooth weighted round-robin balancer partitioned per service.
func NewWRRBalancer() Balancer {
	return &balancer{kind: "wrr", services: make(map[string]*serviceScores)}
}

func (b *balancer) Name() string { return b.kind }

func (b *balancer) Pick(ctx context.Context, ns []Node) (Node, DoneFunc, error) {
	return b.pickFor(ctx, "", ns)
}

func (b *balancer) serviceKey(override string, ns []Node) string {
	if override != "" {
		return override
	}
	svc := ns[0].Instance.Name
	for _, n := range ns[1:] {
		if n.Instance.Name != svc {
			return ""
		}
	}
	return svc
}

func nodeScoreKey(n Node) string {
	return n.Instance.Name + "|" + n.Endpoint
}

func (b *balancer) pruneLocked(svcKey string, ss *serviceScores, ns []Node, now time.Time) {
	pruneAll := len(ss.entries) > max(len(ns)*2, pruneMinEntries)
	ss.picks++
	if !pruneAll && ss.picks < pruneEveryPicks {
		return
	}
	ss.picks = 0
	live := make(map[string]struct{}, len(ns))
	for _, n := range ns {
		live[nodeScoreKey(n)] = struct{}{}
	}
	maps.DeleteFunc(ss.entries, func(k string, sc *score) bool {
		_, ok := live[k]
		return !ok && sc.pending == 0 && (pruneAll || now.Sub(sc.lastSeen) > scoreIdleTTL)
	})
	if len(b.services) > maxBalancerServices {
		maps.DeleteFunc(b.services, func(k string, other *serviceScores) bool {
			if k == svcKey || now.Sub(other.lastUsed) <= scoreIdleTTL {
				return false
			}
			for _, sc := range other.entries {
				if sc.pending != 0 {
					return false
				}
			}
			return true
		})
	}
}

func (b *balancer) pickFor(ctx context.Context, svcOverride string, ns []Node) (Node, DoneFunc, error) {
	if ctx == nil {
		return Node{}, nil, errors.New("client: nil context")
	}
	if len(ns) == 0 {
		return Node{}, nil, errors.New("client: empty choices")
	}
	if err := ctx.Err(); err != nil {
		return Node{}, nil, err
	}
	svcKey := b.serviceKey(svcOverride, ns)

	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	ss := b.services[svcKey]
	if ss == nil {
		ss = &serviceScores{entries: make(map[string]*score)}
		b.services[svcKey] = ss
	}
	ss.lastUsed = now

	var sumLat float64
	var warm int
	for _, n := range ns {
		if sc := ss.entries[nodeScoreKey(n)]; sc != nil {
			sc.lastSeen = now
			if sc.latency > 0 {
				sumLat += sc.latency
				warm++
			}
		}
	}
	initLat := float64(time.Millisecond)
	if warm > 0 {
		initLat = sumLat / float64(warm)
	}
	b.pruneLocked(svcKey, ss, ns, now)

	state := func(i int) *score {
		k := nodeScoreKey(ns[i])
		sc := ss.entries[k]
		if sc == nil {
			sc = &score{latency: initLat, lastSeen: now}
			ss.entries[k] = sc
		}
		return sc
	}

	best := 0
	if b.kind == "wrr" {
		total := 0.0
		for i, n := range ns {
			w := n.Weight
			if !(w > 0) || math.IsInf(w, 0) {
				w = 1
			}
			total += w
			state(i).current += w
			if state(i).current > state(best).current {
				best = i
			}
		}
		state(best).current -= total
		return ns[best], func(time.Duration, error) {}, nil
	}

	cost := func(v *score) float64 { return max(1, v.latency) * float64(v.pending+1) }
	best = rand.IntN(len(ns))
	if len(ns) > 1 {
		j := (best + 1 + rand.IntN(len(ns)-1)) % len(ns)
		if cost(state(j)) < cost(state(best)) {
			best = j
		}
	}
	s := state(best)
	s.pending++
	var once sync.Once
	return ns[best], func(t time.Duration, e error) {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			s.pending--
			t = max(t, 0)
			if e != nil {
				t = max(t, time.Second)
			}
			s.latency += 0.25 * (float64(t) - s.latency)
		})
	}, nil
}
