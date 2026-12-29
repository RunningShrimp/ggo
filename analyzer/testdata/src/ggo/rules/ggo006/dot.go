package clients

import . "net/http"

func dotImportBypass() {
	_, _ = Get("https://example.com") // want `uses http.DefaultClient without a Timeout`
}
