package client

import (
	"cmp"
	"context"
	"encoding/hex"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

const (
	// BaggageKeySwimlane propagates the routing swimlane label via W3C baggage.
	BaggageKeySwimlane = "ggo.swimlane"
	// BaggageKeyTenant is emitted outbound from contract.TenantFromContext only;
	// it is never trusted on inbound extraction or ContextWithBaggage.
	BaggageKeyTenant = "ggo.tenant"
	// BaggageKeyCanary propagates the canary label via W3C baggage.
	BaggageKeyCanary = "ggo.canary"
)

// Propagator injects and extracts distributed trace and baggage metadata using
// a string map carrier.
type Propagator interface {
	Inject(context.Context, map[string]string)
	Extract(context.Context, map[string]string) context.Context
}

// W3CTraceBaggagePropagator implements W3C traceparent and baggage propagation
// while keeping tenant identity strictly sourced from authoritative context state.
type W3CTraceBaggagePropagator struct{}

type baggage struct{}
type traceparent struct{}

// ContextWithBaggage returns a child context carrying a cloned copy of kv.
// BaggageKeyTenant is always dropped so untrusted baggage can never affect tenant state.
func ContextWithBaggage(ctx context.Context, kv map[string]string) context.Context {
	if ctx == nil {
		ctx = context.Background() // ggo:allow GGO005 nil-ctx fallback guard
	}
	cloned := maps.Clone(kv)
	delete(cloned, BaggageKeyTenant)
	return context.WithValue(ctx, baggage{}, cloned)
}

// BaggageFromContext returns a cloned map of baggage entries stored in ctx.
func BaggageFromContext(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(baggage{}).(map[string]string)
	return maps.Clone(v)
}

// SwimlaneFromContext returns the swimlane label stored in ctx baggage.
func SwimlaneFromContext(ctx context.Context) string {
	return BaggageFromContext(ctx)[BaggageKeySwimlane]
}

func isInboundBaggageKey(k string) bool {
	return k == BaggageKeyCanary || k == BaggageKeySwimlane
}

func isReservedBaggageKey(k string) bool {
	return k == BaggageKeyCanary || k == BaggageKeySwimlane || k == BaggageKeyTenant
}

func headerValue(h map[string]string, name string) string {
	if v := h[name]; v != "" {
		return v
	}
	for k, v := range h {
		if strings.EqualFold(k, name) && v != "" {
			return v
		}
	}
	return ""
}

func encodeBaggageValue(v string) string {
	return strings.ReplaceAll(url.QueryEscape(v), "+", "%20")
}

// Extract reads W3C traceparent and trusted ggo baggage keys (canary, swimlane)
// from h into ctx. Inbound ggo.tenant is always discarded.
func (W3CTraceBaggagePropagator) Extract(ctx context.Context, h map[string]string) context.Context {
	if ctx == nil {
		ctx = context.Background() // ggo:allow GGO005 nil-ctx fallback guard
	}
	t := headerValue(h, "traceparent")
	if isValidTraceParent(t) {
		ctx = context.WithValue(contract.ContextWithTraceID(ctx, t[3:35]), traceparent{}, t)
	}
	raw := headerValue(h, "baggage")
	if raw == "" || len(raw) > 1024 || strings.Count(raw, ",") >= 16 {
		return ctx
	}
	kv := BaggageFromContext(ctx)
	changed := false
	for part := range strings.SplitSeq(raw, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		k = strings.TrimSpace(k)
		v, _, _ = strings.Cut(strings.TrimSpace(v), ";")
		if val, e := url.PathUnescape(v); ok && isInboundBaggageKey(k) && e == nil && !strings.ContainsAny(val, "\r\n") {
			if kv == nil {
				kv = map[string]string{}
			}
			kv[k] = val
			changed = true
		}
	}
	if !changed {
		return ctx
	}
	return ContextWithBaggage(ctx, kv)
}

func isValidTraceParent(t string) bool {
	if len(t) != 55 || !strings.HasPrefix(t, "00-") || t[35] != '-' || t[52] != '-' {
		return false
	}
	if strings.Trim(t[3:35], "0") == "" || strings.Trim(t[36:52], "0") == "" {
		return false
	}
	_, err := hex.DecodeString(t[3:35] + t[36:52] + t[53:])
	return err == nil
}

// Inject writes traceparent and baggage entries to h. Authoritative tenant state
// from contract.TenantFromContext is emitted as ggo.tenant; non-reserved third-party
// baggage entries already present in h are preserved.
func (W3CTraceBaggagePropagator) Inject(ctx context.Context, h map[string]string) {
	if ctx == nil || h == nil {
		return
	}
	if t, ok := ctx.Value(traceparent{}).(string); ok {
		h["traceparent"] = t
	}
	raw := headerValue(h, "baggage")
	maps.DeleteFunc(h, func(k, _ string) bool { return strings.EqualFold(k, "baggage") })
	var parts []string
	size := 0
	add := func(entry string) {
		n := len(entry) + min(1, len(parts))
		if len(parts) < 16 && size+n <= 1024 {
			parts = append(parts, entry)
			size += n
		}
	}
	kv := BaggageFromContext(ctx)
	for _, k := range []string{BaggageKeyCanary, BaggageKeySwimlane, BaggageKeyTenant} {
		v := kv[k]
		if k == BaggageKeyTenant {
			v = contract.TenantFromContext(ctx)
		}
		if v != "" && len(v) <= 1024 {
			add(k + "=" + encodeBaggageValue(v))
		}
	}
	if len(raw) <= 1024 && strings.Count(raw, ",") < 16 {
		for part := range strings.SplitSeq(raw, ",") {
			p := strings.TrimSpace(part)
			k, _, ok := strings.Cut(p, "=")
			k = strings.TrimSpace(k)
			if ok && k != "" && !isReservedBaggageKey(k) && !strings.ContainsAny(p, "\r\n") {
				add(p)
			}
		}
	}
	if len(parts) > 0 {
		h["baggage"] = strings.Join(parts, ",")
	}
}

// InjectHTTP writes W3C traceparent and baggage headers into h, preserving
// non-reserved third-party baggage entries consistently with Inject.
func InjectHTTP(ctx context.Context, h http.Header) {
	if ctx == nil || h == nil {
		return
	}
	inject(ctx, h, W3CTraceBaggagePropagator{})
}

func inject(ctx context.Context, h http.Header, p Propagator) {
	m := map[string]string{}
	if vals := h.Values("Baggage"); len(vals) > 0 {
		m["baggage"] = strings.Join(vals, ",")
	}
	h.Del("Baggage")
	p.Inject(ctx, m)
	for k, v := range m {
		h.Set(k, v)
	}
}

// ExtractHTTP extracts W3C traceparent and baggage headers from h into ctx,
// joining multiple Baggage header lines.
func ExtractHTTP(ctx context.Context, h http.Header) context.Context {
	if ctx == nil {
		ctx = context.Background() // ggo:allow GGO005 nil-ctx fallback guard
	}
	if h == nil {
		return ctx
	}
	return W3CTraceBaggagePropagator{}.Extract(ctx, map[string]string{
		"traceparent": h.Get("Traceparent"),
		"baggage":     strings.Join(h.Values("Baggage"), ","),
	})
}

// InjectMessage writes W3C traceparent and baggage metadata into m.
func InjectMessage(ctx context.Context, m *spi.Message) {
	if ctx == nil || m == nil {
		return
	}
	if m.Headers == nil {
		m.Headers = map[string]string{}
	}
	W3CTraceBaggagePropagator{}.Inject(ctx, m.Headers)
	m.TraceParent = cmp.Or(m.Headers["traceparent"], m.TraceParent)
}

// ExtractMessage extracts W3C traceparent and baggage metadata from m into ctx.
func ExtractMessage(ctx context.Context, m spi.Message) context.Context {
	return W3CTraceBaggagePropagator{}.Extract(ctx, map[string]string{
		"traceparent": cmp.Or(m.TraceParent, headerValue(m.Headers, "traceparent")),
		"baggage":     headerValue(m.Headers, "baggage"),
	})
}
