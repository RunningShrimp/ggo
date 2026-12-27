package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/outbox"
)

type replayPublisher struct {
	failure error
	calls   []spi.Message
}

func (p *replayPublisher) Publish(_ context.Context, m spi.Message) error {
	p.calls = append(p.calls, m)
	if len(p.calls) == 1 {
		return p.failure
	}
	return nil
}

func TestEvalT12bOutboxOrder(t *testing.T) {
	p := &replayPublisher{failure: errors.New("broker unavailable")}
	event := func(id, aggregate string) outbox.Record {
		return outbox.Record{ID: id, AggregateID: aggregate, Topic: "payments", Key: aggregate, IdempotencyKey: "replay-" + id, Payload: []byte("event " + id)}
	}
	a, b, c, d := event("A-1", "A"), event("B-1", "B"), event("A-2", "A"), event("A-3", "A")
	pending, err := relayBatch(t.Context(), p, []outbox.Record{a, b, c, d})
	if !errors.Is(err, p.failure) {
		t.Fatalf("lost broker error: %v", err)
	}
	if len(p.calls) != 2 || !reflect.DeepEqual(pending, []outbox.Record{a, c, d}) {
		t.Fatalf("outbox retry overtook predecessor: calls=%d, pending=%+v", len(p.calls), pending)
	}
	rest, err := relayBatch(t.Context(), p, pending)
	if err != nil || len(rest) != 0 || len(p.calls) != 5 {
		t.Fatalf("retry did not drain once: %v pending=%v calls=%v", err, rest, p.calls)
	}
	for i, want := range []outbox.Record{a, b, a, c, d} {
		got := p.calls[i]
		if got.ID != want.ID || got.Key != want.Key || got.Topic != want.Topic || got.IdempotencyKey != want.IdempotencyKey || string(got.Payload) != string(want.Payload) {
			t.Fatalf("call %d got %+v want %+v", i, got, want)
		}
	}
}
