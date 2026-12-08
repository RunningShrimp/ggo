// Package clients exercises GGO006 alone: http.Client and http.DefaultClient
// must carry an explicit Timeout.
package clients

import (
	"net/http"
	"time"
)

var client = &http.Client{} // want `http.Client created without a Timeout`
var clientOK = &http.Client{Timeout: 5 * time.Second}
var defaultClient = http.DefaultClient // want `http.DefaultClient has no Timeout`
