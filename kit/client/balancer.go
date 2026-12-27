package client

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"
)

type Balancer interface {
	Name() string
	Pick(context.Context, []Node) (Node, DoneFunc, error)
}
type score struct {
	current, latency float64
	pending          int
}
type balancer struct {
	kind   string
	mu     sync.Mutex
	scores map[string]*score
}

func NewP2CBalancer() Balancer   { return &balancer{kind: "p2c", scores: make(map[string]*score)} }
func NewWRRBalancer() Balancer   { return &balancer{kind: "wrr", scores: make(map[string]*score)} }
func (b *balancer) Name() string { return b.kind }
func (b *balancer) Pick(ctx context.Context, ns []Node) (Node, DoneFunc, error) {
	if len(ns) == 0 {
		return Node{}, nil, errors.New("client: empty choices")
	}
	if ctx.Err() != nil {
		return Node{}, nil, ctx.Err()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	state := func(i int) *score {
		k := ns[i].Instance.Name + "|" + ns[i].Endpoint
		if b.scores[k] == nil {
			b.scores[k] = new(score)
		}
		return b.scores[k]
	}
	best := 0
	if b.kind == "wrr" {
		total := 0.0
		for i, n := range ns {
			w := n.Weight
			if !(w > 0) {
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
			if e != nil {
				t = max(t, time.Second)
			}
			s.latency += 0.25 * (float64(t) - s.latency)
		})
	}, nil
}
