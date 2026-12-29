package clients

import (
	nethttp "net/http"
	"time"
)

var client = &nethttp.Client{}               // want `http.Client created without a Timeout`
var clientZero = &nethttp.Client{Timeout: 0} // want `http.Client created without a Timeout`
var clientNeg = &nethttp.Client{Timeout: -1} // want `http.Client created without a Timeout`
var clientZeroVal nethttp.Client             // want `http.Client created without a Timeout`
var clientNew = new(nethttp.Client)          // want `http.Client created without a Timeout`
var clientNil *nethttp.Client                // ggo:allow GGO003 — nil placeholder
var clientOK = &nethttp.Client{Timeout: 5 * time.Second}
var clientRespHdrOK = &nethttp.Client{Transport: &nethttp.Transport{ResponseHeaderTimeout: 3 * time.Second}}
var defaultClient = nethttp.DefaultClient // want `http.DefaultClient has no Timeout`

// ggo:allow GGO006 — SSE long-lived connection
var sseClient = &nethttp.Client{}

func fetch(r *nethttp.Request) {
	_ = r.Header.Get("Content-Type")                    // method on http.Header, NOT http.Get
	_, _ = nethttp.Get("https://example.com")           // want `uses http.DefaultClient without a Timeout`
	_, _ = nethttp.Post("https://example.com", "", nil) // want `uses http.DefaultClient without a Timeout`
	_, _ = nethttp.Head("https://example.com")          // want `uses http.DefaultClient without a Timeout`
}
