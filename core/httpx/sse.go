package httpx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// SSEEvent represents a single Server-Sent Event frame.
type SSEEvent struct {
	ID, Event, Data string
	Retry           time.Duration
}

// WriteSSE streams one flushed frame per event until cancellation or channel close.
func WriteSSE(ctx context.Context, w http.ResponseWriter, src <-chan SSEEvent) error {
	if ctx == nil {
		return errors.New("httpx: nil context")
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	// Interrupt a blocked network write and join before the writer is reused.
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		defer func() { _ = recover() }()
		_ = rc.SetWriteDeadline(time.Now())
	})
	defer func() {
		if !stop() {
			<-done
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e, ok := <-src:
			if err := ctx.Err(); err != nil || !ok {
				return err
			}
			if strings.ContainsAny(e.ID, "\r\n\x00") || strings.ContainsAny(e.Event, "\r\n\x00") {
				return errors.New("httpx: invalid SSE id or event")
			}
			if e.Retry < 0 {
				return errors.New("httpx: negative SSE retry")
			}
			var frame strings.Builder
			if e.ID != "" {
				fmt.Fprintf(&frame, "id: %s\n", e.ID)
			}
			if e.Event != "" {
				fmt.Fprintf(&frame, "event: %s\n", e.Event)
			}
			if e.Retry > 0 {
				ms := e.Retry.Milliseconds()
				if ms == 0 {
					ms = 1
				}
				fmt.Fprintf(&frame, "retry: %d\n", ms)
			}
			data := strings.ReplaceAll(strings.ReplaceAll(e.Data, "\r\n", "\n"), "\r", "\n")
			for line := range strings.SplitSeq(data, "\n") {
				fmt.Fprintf(&frame, "data: %s\n", line)
			}
			frame.WriteByte('\n')
			if _, err := w.Write([]byte(frame.String())); err != nil {
				if cerr := ctx.Err(); cerr != nil {
					return cerr
				}
				return err
			}
			if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				if cerr := ctx.Err(); cerr != nil {
					return cerr
				}
				return err
			}
		}
	}
}
