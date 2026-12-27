package aiobs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"go.opentelemetry.io/otel/trace"
)

// firstWriter observes the first encoded event without copying stream data.
// Unwrap keeps ResponseController flush and write deadline support intact.
type firstWriter struct {
	http.ResponseWriter
	start time.Time
	first *time.Timer
	ttft  time.Duration
}

// A provider may echo request content. Callers can still classify failures
// with errors.Is/As without exposing that content in the default message.
type streamFailure struct{ cause error }

func (e *streamFailure) Error() string { return "aiobs: stream failed" }
func (e *streamFailure) Unwrap() error { return e.cause }

func (w *firstWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *firstWriter) Write(frame []byte) (int, error) {
	if w.first != nil {
		if !w.first.Stop() {
			return 0, context.DeadlineExceeded
		}
		w.first = nil
		w.ttft = time.Since(w.start)
	}
	n, err := w.ResponseWriter.Write(frame)
	if err == nil && n != len(frame) {
		err = io.ErrShortWrite
	}
	return n, err
}

// StreamToSSE forwards decoded upstream events directly to httpx.WriteSSE.
// open must use the provided context for network calls and stop its producer
// and close the channel on cancellation. The optional snapshot must be safe
// to call immediately after cancellation. Only pre-stream 429s are retried.
func (i *Instrumentor) StreamToSSE(ctx context.Context, w http.ResponseWriter, model string,
	open func(context.Context) (<-chan httpx.SSEEvent, func() Usage, error)) (err error) {
	if ctx == nil || contract.IsNil(w) || open == nil {
		return errors.New("aiobs: context, writer and opener required")
	}
	start := time.Now()
	ctx, span := i.tracer.Start(ctx, "gen_ai.client.stream", trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindClient))
	defer span.End()
	stream, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(30*time.Second, func() { cancel(context.DeadlineExceeded) })
	writer := &firstWriter{ResponseWriter: w, start: start, first: timer}
	var snapshot func() Usage
	retries := 0
	defer func() {
		elapsed := time.Since(start)
		timer.Stop()
		cancel(nil)
		if err != nil && err != context.Canceled && err != context.DeadlineExceeded {
			err = &streamFailure{cause: err}
		}
		var u Usage
		if snapshot != nil {
			u = snapshot()
		}
		if u.Model == "" {
			u.Model = model
		}
		if u.TTFT <= 0 {
			u.TTFT = writer.ttft
		}
		u.Duration = elapsed
		u.Retries429 += retries
		i.record(ctx, span, u, err)
	}()

	for {
		if cause := context.Cause(stream); cause != nil {
			return cause
		}
		attempt, stop := context.WithCancel(stream)
		events, usage, openErr := open(attempt)
		if openErr == nil {
			snapshot = usage
			if events == nil {
				stop()
				return errors.New("aiobs: missing event stream")
			}
			err = httpx.WriteSSE(attempt, writer, events)
			stop()
			if cause := context.Cause(stream); cause != nil {
				return cause
			}
			return err
		}
		stop()
		if cause := context.Cause(stream); cause != nil {
			return cause
		}
		status, ok := errors.AsType[interface {
			error
			HTTPStatus() int
		}](openErr)
		if !ok || status.HTTPStatus() != http.StatusTooManyRequests || retries >= i.cfg.retries {
			snapshot = usage
			return openErr
		}
		select {
		case <-stream.Done():
			return context.Cause(stream)
		case <-time.After(100 * time.Millisecond << retries):
			retries++
		}
	}
}
