package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRunCountsEveryRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	s, err := run(config{URL: srv.URL, Rate: 200, Duration: 300 * time.Millisecond, Concurrency: 8, Timeout: 2 * time.Second}, &buf)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if s.Planned != 60 {
		t.Fatalf("planned = %d, want 60", s.Planned)
	}
	if s.Sent == 0 || s.Completed != s.Sent {
		t.Fatalf("sent=%d completed=%d, want equal and >0", s.Sent, s.Completed)
	}
	if s.OK != s.Sent || s.Failed != 0 || s.Timeouts != 0 {
		t.Fatalf("ok=%d failed=%d timeouts=%d, want ok==sent", s.OK, s.Failed, s.Timeouts)
	}
	if s.Dropped != s.Planned-s.Sent {
		t.Fatalf("dropped accounting broken: %d", s.Dropped)
	}
	if s.P95Ms <= 0 || s.RPS <= 0 {
		t.Fatalf("p95=%v rps=%v, want >0", s.P95Ms, s.RPS)
	}
}

func TestRunRejectsBadConfig(t *testing.T) {
	if _, err := run(config{URL: "http://x", Rate: 0, Duration: time.Second, Concurrency: 1, Timeout: time.Second}, &bytes.Buffer{}); err == nil {
		t.Fatal("rate=0 must error")
	}
	if _, err := run(config{Rate: 1, Duration: time.Second, Concurrency: 1, Timeout: time.Second}, &bytes.Buffer{}); err == nil {
		t.Fatal("empty url must error")
	}
}
