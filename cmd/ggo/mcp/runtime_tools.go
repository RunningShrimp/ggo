package mcp

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type traceSpanEntry = map[string]any

type traceInspectIn struct {
	AdminURL     string  `json:"admin_url,omitempty"`
	TraceID      string  `json:"trace_id,omitempty"`
	Route        string  `json:"route,omitempty"`
	StatusGTE    int     `json:"status_gte,omitempty"`
	MinLatencyMs float64 `json:"min_latency_ms,omitempty"`
	Limit        int     `json:"limit,omitempty"`
}

type traceInspectOut struct {
	Source    string           `json:"source"`
	Total     int              `json:"total"`
	Dropped   uint64           `json:"dropped"`
	Truncated bool             `json:"truncated,omitempty"`
	Spans     []traceSpanEntry `json:"spans"`
}

type smokeCallIn struct {
	Method      string            `json:"method"`
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body,omitempty"`
	AdminURL    string            `json:"admin_url,omitempty"`
	Snapshot    string            `json:"snapshot,omitempty"` // 可选：root 限域 OpenAPI 快照路径
	TimeoutSec  int               `json:"timeout_sec,omitempty"`
	FetchTraces *bool             `json:"fetch_traces,omitempty"` // 默认 true
}

type smokeCallOut struct {
	TraceID        string           `json:"trace_id"`
	Status         int              `json:"status"`
	LatencyMs      float64          `json:"latency_ms"`
	ContentType    string           `json:"content_type,omitempty"`
	BodyPreview    string           `json:"body_preview,omitempty"`
	ContractIssues []string         `json:"contract_issues,omitempty"`
	TraceError     string           `json:"trace_error,omitempty"`
	Truncated      bool             `json:"truncated,omitempty"`
	Spans          []traceSpanEntry `json:"spans,omitempty"`
}

func validateLoopbackURL(raw string, admin bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" || u.Scheme != "http" && (admin || u.Scheme != "https") || admin && (u.RawQuery != "" || u.ForceQuery || u.Path != "" && u.Path != "/") {
		return nil, errors.New("expected a loopback HTTP URL without credentials")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host != "localhost" {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.IsLoopback() || !ip.Unmap().IsLoopback() || host != "127.0.0.1" && host != "::1" {
			return nil, errors.New("only 127.0.0.1, ::1 and localhost are allowed")
		}
	}
	if port := u.Port(); port != "" || strings.HasSuffix(u.Host, ":") {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("invalid port")
		}
		u.Host = net.JoinHostPort(host, port)
	} else if host != "::1" {
		u.Host = host
	}
	return u, nil
}

// Pin the actual connection independently of proxy configuration and DNS.
func dialLoopback(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	if host == "localhost" {
		c, err := d.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
		if err == nil {
			return c, nil
		}
		host = "::1"
	}
	if host != "127.0.0.1" && host != "::1" {
		return nil, errors.New("non-loopback dial blocked")
	}
	return d.DialContext(ctx, network, net.JoinHostPort(host, port))
}

func localRequest(req *http.Request) (*http.Response, []byte, error) {
	client := http.Client{
		Timeout:       30 * time.Second,
		Transport:     &http.Transport{Proxy: nil, DialContext: dialLoopback, DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res, data, err
}

func adminURL(raw string) (*url.URL, error) {
	if raw == "" {
		raw = cmp.Or(os.Getenv("GGO_DEV_ADMIN_ADDR"), "http://127.0.0.1:9091")
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
	}
	return validateLoopbackURL(raw, true)
}

func readTraces(ctx context.Context, u *url.URL, in traceInspectIn) (traceInspectOut, error) {
	q := url.Values{
		"trace_id": {in.TraceID}, "route": {in.Route},
		"status_gte":     {strconv.Itoa(in.StatusGTE)},
		"min_latency_ms": {strconv.FormatFloat(in.MinLatencyMs, 'f', -1, 64)},
		"limit":          {strconv.Itoa(min(cmp.Or(in.Limit, 50), 200))},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.JoinPath("debug/traces").String()+"?"+q.Encode(), nil)
	var out traceInspectOut
	if err != nil {
		return out, err
	}
	res, data, err := localRequest(req)
	if err != nil {
		return out, err
	}
	if res.StatusCode == 404 {
		return out, errors.New("start ggo dev with GGO_DEV_TRACE_INSPECT=1 and WithTraceBuffer on a loopback admin listener")
	}
	if res.StatusCode != 200 || json.Unmarshal(data, &out) != nil || out.Spans == nil {
		return traceInspectOut{}, fmt.Errorf("invalid trace response (HTTP %d, limit 1 MiB)", res.StatusCode)
	}
	if in.TraceID != "" && slices.ContainsFunc(out.Spans, func(span traceSpanEntry) bool { return span["trace_id"] != in.TraceID }) {
		return traceInspectOut{}, errors.New("admin returned spans for a different trace")
	}
	out.Source = u.String()
	out.Truncated = out.Truncated || len(out.Spans) < out.Total
	return out, nil
}

func (h *harness) toolTrace(ctx context.Context, _ *sdkmcp.CallToolRequest, in traceInspectIn) (*sdkmcp.CallToolResult, traceInspectOut, error) {
	u, err := adminURL(in.AdminURL)
	if err != nil {
		return nil, traceInspectOut{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := readTraces(ctx, u, in)
	if err != nil {
		return nil, traceInspectOut{}, err
	}
	trimSlice(&out.Spans, &out.Truncated, &out, h.opts.MaxChars)
	if b, _ := json.Marshal(out); len(b) > h.opts.MaxChars {
		return nil, traceInspectOut{}, errors.New("max-chars too small for trace report")
	}
	return nil, out, nil
}

func (h *harness) toolSmoke(ctx context.Context, _ *sdkmcp.CallToolRequest, in smokeCallIn) (*sdkmcp.CallToolResult, smokeCallOut, error) {
	var out smokeCallOut
	u, err := validateLoopbackURL(in.URL, false)
	if err != nil {
		return nil, out, err
	}
	if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"}, in.Method) || in.TimeoutSec < 0 || len(in.Body) > 1<<20 {
		return nil, out, errors.New("invalid smoke method, timeout or payload")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(min(cmp.Or(in.TimeoutSec, 10), 30))*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, in.Method, u.String(), strings.NewReader(in.Body))
	if err != nil {
		return nil, out, err
	}
	for k, v := range in.Headers {
		switch http.CanonicalHeaderKey(k) {
		case "Host", "Forwarded", "X-Real-Ip", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Traceparent", "Tracestate", "Baggage", "Proxy-Authorization":
			return nil, out, errors.New("reserved header")
		}
		req.Header.Set(k, v)
	}
	var admins []*url.URL
	if in.FetchTraces == nil || *in.FetchTraces {
		urls := []string{in.AdminURL}
		if peers := os.Getenv("GGO_DEV_TRACE_PEERS"); peers != "" {
			for peer := range strings.SplitSeq(peers, ",") {
				if peer = strings.TrimSpace(peer); peer != "" {
					if !strings.Contains(peer, "://") {
						peer = "http://" + peer
					}
					urls = append(urls, peer)
				}
			}
		}
		seen := map[string]bool{}
		for _, raw := range urls {
			admin, err := adminURL(strings.TrimSpace(raw))
			if err != nil {
				return nil, out, err
			}
			key := admin.String()
			if seen[key] {
				continue
			}
			if len(admins) >= 8 {
				return nil, out, errors.New("too many trace peers")
			}
			seen[key] = true
			admins = append(admins, admin)
		}
	}
	var doc *contract.Snapshot
	if in.Snapshot != "" {
		if doc, _, _, err = contract.Load(in.Snapshot, contract.LoadOptions{Root: h.opts.Root}); err != nil {
			return nil, out, err
		}
	}
	var ids [24]byte
	rand.Read(ids[:])
	out.TraceID = fmt.Sprintf("%x", ids[:16])
	req.Header.Set("traceparent", fmt.Sprintf("00-%s-%x-01", out.TraceID, ids[16:]))
	start := time.Now()
	res, body, err := localRequest(req)
	if err != nil {
		return nil, out, err
	}
	out.LatencyMs = float64(time.Since(start)) / float64(time.Millisecond)
	out.Status, out.ContentType = res.StatusCode, res.Header.Get("Content-Type")
	if doc != nil {
		media, _, _ := mime.ParseMediaType(out.ContentType)
		if err = doc.CheckResponse(in.Method, u.Path, out.Status, media, body); err != nil {
			out.ContractIssues = []string{err.Error()}
		}
	}
	for _, admin := range admins {
		for attempt := 0; attempt < 3; attempt++ {
			traces, err := readTraces(ctx, admin, traceInspectIn{TraceID: out.TraceID})
			if err != nil {
				out.TraceError = err.Error()
				break
			}
			out.Spans = append(out.Spans, traces.Spans...)
			out.Truncated = out.Truncated || traces.Truncated
			if len(traces.Spans) != 0 || attempt == 2 {
				break
			}
			select {
			case <-ctx.Done():
				return nil, out, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	preview := min(len(body), h.opts.MaxChars/4)
	out.BodyPreview = trimUTF8(string(body), preview)
	out.Truncated = out.Truncated || len(body) > len(out.BodyPreview) || len(body) == 1<<20
	trimSlice(&out.Spans, &out.Truncated, &out, h.opts.MaxChars)
	for {
		b, _ := json.Marshal(out)
		if len(b) <= h.opts.MaxChars {
			return nil, out, nil
		}
		if len(out.BodyPreview) == 0 {
			return nil, smokeCallOut{}, errors.New("max-chars too small for smoke report")
		}
		out.BodyPreview, out.Truncated = trimUTF8(out.BodyPreview, len(out.BodyPreview)/2), true
	}
}
