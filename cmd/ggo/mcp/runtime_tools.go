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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type smokeCallIn struct {
	Method     string            `json:"method"`
	URL        string            `json:"url"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
	Snapshot   string            `json:"snapshot,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"`
}

type smokeCallOut struct {
	TraceID        string   `json:"trace_id"`
	Status         int      `json:"status"`
	LatencyMs      float64  `json:"latency_ms"`
	ContentType    string   `json:"content_type,omitempty"`
	BodyPreview    string   `json:"body_preview,omitempty"`
	ContractIssues []string `json:"contract_issues,omitempty"`
	Truncated      bool     `json:"truncated,omitempty"`
}

func isBlockedSmokePort(port uint16) bool {
	if port < 1024 {
		return true
	}
	switch port {
	case 2375, 2376, 2379, 2380, 4222, 5432, 6379, 6443,
		8001, 8200, 8500, 8848, 9092, 9200, 9222, 9901,
		10250, 10255, 11211, 18888, 18889, 18890, 27017:
		return true
	}
	return false
}

func validateLoopbackURL(raw string, allowPorts map[uint16]bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("expected a loopback HTTP URL without credentials")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host != "localhost" {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.IsLoopback() || !ip.Unmap().IsLoopback() || (host != "127.0.0.1" && host != "::1") {
			return nil, errors.New("only 127.0.0.1, ::1 and localhost are allowed")
		}
	}
	portNum := uint16(80)
	if u.Scheme == "https" {
		portNum = 443
	}
	if port := u.Port(); port != "" || strings.HasSuffix(u.Host, ":") {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, errors.New("invalid port")
		}
		portNum = uint16(n)
		u.Host = net.JoinHostPort(host, port)
	} else if host != "::1" {
		u.Host = host
	}
	if isBlockedSmokePort(portNum) && !allowPorts[portNum] {
		return nil, fmt.Errorf("port %d is blocked for smoke calls (allow via --smoke-allow-ports)", portNum)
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

func isReservedSmokeHeader(name string) bool {
	canon := http.CanonicalHeaderKey(name)
	if strings.HasPrefix(canon, "X-Ggo-Test-") {
		return true
	}
	switch canon {
	case "Host", "Forwarded", "X-Real-Ip", "X-Forwarded-For", "X-Forwarded-Host",
		"X-Forwarded-Proto", "X-Forwarded-Port", "X-Original-Url", "X-Rewrite-Url",
		"Connection", "Transfer-Encoding", "Upgrade",
		"Traceparent", "Tracestate", "Baggage", "Proxy-Authorization":
		return true
	default:
		return false
	}
}

func localRequest(req *http.Request) (int, string, []byte, error) {
	client := http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            dialLoopback,
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, res.Header.Get("Content-Type"), data, err
}

func (h *harness) toolSmoke(
	ctx context.Context,
	_ *sdkmcp.CallToolRequest,
	in smokeCallIn,
) (*sdkmcp.CallToolResult, smokeCallOut, error) {
	var out smokeCallOut
	u, err := validateLoopbackURL(in.URL, h.opts.SmokeAllowPorts)
	if err != nil {
		return nil, out, err
	}
	allowed := []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"}
	if !slices.Contains(allowed, in.Method) || in.TimeoutSec < 0 || len(in.Body) > 1<<20 {
		return nil, out, errors.New("invalid smoke method, timeout or payload")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(min(cmp.Or(in.TimeoutSec, 10), 30))*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, in.Method, u.String(), strings.NewReader(in.Body))
	if err != nil {
		return nil, out, err
	}
	for k, v := range in.Headers {
		if isReservedSmokeHeader(k) {
			return nil, out, fmt.Errorf("reserved header %q", k)
		}
		req.Header.Set(k, v)
	}
	var doc *contract.Snapshot
	if in.Snapshot != "" {
		if doc, _, _, err = contract.Load(in.Snapshot, contract.LoadOptions{Root: h.opts.Root}); err != nil {
			return nil, out, err
		}
	}
	var ids [24]byte
	_, _ = rand.Read(ids[:])
	out.TraceID = fmt.Sprintf("%x", ids[:16])
	req.Header.Set("traceparent", fmt.Sprintf("00-%s-%x-01", out.TraceID, ids[16:]))
	start := time.Now()
	status, contentType, body, err := localRequest(req)
	if err != nil {
		return nil, out, err
	}
	out.LatencyMs = float64(time.Since(start)) / float64(time.Millisecond)
	out.Status, out.ContentType = status, contentType
	if doc != nil {
		media, _, _ := mime.ParseMediaType(out.ContentType)
		if err = doc.CheckResponse(in.Method, u.EscapedPath(), out.Status, media, body); err != nil {
			out.ContractIssues = []string{err.Error()}
		}
	}
	out.BodyPreview = trimUTF8(string(body), min(len(body), h.opts.MaxChars/4))
	out.Truncated = len(body) > len(out.BodyPreview) || len(body) == 1<<20
	for {
		b, err := json.Marshal(out)
		if err == nil && len(b) <= h.opts.MaxChars {
			return nil, out, nil
		}
		if len(out.BodyPreview) == 0 {
			return nil, smokeCallOut{}, errors.New("max-chars too small for smoke report")
		}
		out.BodyPreview, out.Truncated = trimUTF8(out.BodyPreview, len(out.BodyPreview)/2), true
	}
}
