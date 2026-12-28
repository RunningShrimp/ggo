package aiobs_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RunningShrimp/ggo/contrib/ai"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/goleak"
)

func basic(t *testing.T, opts ...aiobs.Option) *aiobs.Instrumentor {
	t.Helper()
	i, err := aiobs.NewInstrumentor(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func TestAIStreamToSSECancelsUpstreamOnDisconnect(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	i := basic(t)
	stopped := make(chan struct{})
	outcome := make(chan error, 1)
	var wg sync.WaitGroup
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outcome <- i.StreamToSSE(r.Context(), w, "chat", func(up context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
			ch := make(chan httpx.SSEEvent, 1)
			ch <- httpx.SSEEvent{Data: "hello"}
			wg.Go(func() {
				defer close(stopped)
				defer close(ch)
				<-up.Done()
			})
			return ch, nil, nil
		})
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	frame := make([]byte, len("data: hello\n\n"))
	_, err = io.ReadFull(resp.Body, frame)
	_ = resp.Body.Close()
	if err != nil || string(frame) != "data: hello\n\n" || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("first frame %q: %v", frame, err)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("producer kept generating after HTTP disconnect")
	}
	wg.Wait()
	if err := <-outcome; !errors.Is(err, context.Canceled) {
		t.Fatalf("stream result %v", err)
	}
}

type faultyWriter struct {
	*httptest.ResponseRecorder
	writeErr, flushErr error
}

func (w faultyWriter) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.ResponseRecorder.Write(p)
}
func (w faultyWriter) FlushError() error { return w.flushErr }

func TestAIStreamToSSECancelBeforeUsageOnWriterError(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	want := errors.New("socket gone")
	for _, w := range []faultyWriter{{httptest.NewRecorder(), want, nil}, {httptest.NewRecorder(), nil, want}} {
		calls := 0
		err := basic(t).StreamToSSE(t.Context(), w, "chat", func(up context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
			ch := make(chan httpx.SSEEvent, 1)
			ch <- httpx.SSEEvent{Data: "token"}
			return ch, func() aiobs.Usage {
				calls++
				if up.Err() == nil {
					t.Error("reading usage before canceling upstream")
				}
				close(ch)
				return aiobs.Usage{OutputTokens: 1}
			}, nil
		})
		if !errors.Is(err, want) || calls != 1 {
			t.Fatalf("writer failure %v, usage reads %d", err, calls)
		}
	}
}

func TestAIStreamToSSETimeToFirstTokenAndUsage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := observe(t)
		w := httptest.NewRecorder()
		var producer sync.WaitGroup
		err := o.stream.StreamToSSE(t.Context(), w, "chat", func(up context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
			ch := make(chan httpx.SSEEvent)
			producer.Go(func() {
				defer close(ch)
				time.Sleep(125 * time.Millisecond)
				select {
				case ch <- httpx.SSEEvent{ID: "1", Data: "raw-content\nmore"}:
				case <-up.Done():
					return
				}
				time.Sleep(31 * time.Second)
				select {
				case ch <- httpx.SSEEvent{Data: "end"}:
				case <-up.Done():
				}
			})
			return ch, func() aiobs.Usage { return aiobs.Usage{System: "local", InputTokens: 11, OutputTokens: 7} }, nil
		})
		producer.Wait()
		if err != nil || !w.Flushed || w.Body.String() != "id: 1\ndata: raw-content\ndata: more\n\ndata: end\n\n" {
			t.Fatalf("SSE %v %+v", err, w)
		}
		m := o.metrics(t)
		for key, want := range map[string]float64{"gen_ai.client.time_to_first_token": 0.125, "gen_ai.client.operation.duration": 31.125} {
			if got := m[key].(metricdata.Histogram[float64]).DataPoints[0].Sum; got != want {
				t.Errorf("%s=%v want %v", key, got, want)
			}
		}
		s := o.spans.Ended()[0]
		if attr(s, "gen_ai.request.model") != "chat" || attr(s, "gen_ai.usage.output_tokens") != int64(7) || strings.Contains(fmt.Sprint(s.Attributes()), "raw-content") {
			t.Fatal("unsafe or missing stream metrics")
		}
	})
}

func TestAIStreamToSSEFirstPacketTimeout(t *testing.T) {
	for _, waitOpen := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			i := basic(t)
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			start := time.Now()
			var seen context.Context
			err := i.StreamToSSE(ctx, httptest.NewRecorder(), "chat", func(up context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
				seen = up
				if waitOpen {
					<-up.Done()
					return nil, nil, up.Err()
				}
				return make(chan httpx.SSEEvent), nil, nil
			})
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 30*time.Second || seen.Err() == nil || ctx.Err() != nil {
				t.Fatalf("first packet budget %v %v", time.Since(start), err)
			}
		})
	}
}

func TestAIStreamToSSERetriesOnly429BeforeStreaming(t *testing.T) {
	for _, tc := range []struct {
		name     string
		options  []aiobs.Option
		attempts int
		succeed  bool
		kind     contract.ErrorKind
	}{
		{"default", nil, 3, true, contract.KindRateLimited},
		{"max", []aiobs.Option{aiobs.WithMaxRetries(5)}, 6, false, contract.KindRateLimited},
		{"disabled", []aiobs.Option{aiobs.WithMaxRetries(0)}, 1, false, contract.KindRateLimited},
		{"non429", nil, 1, false, contract.KindUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := observe(t, tc.options...)
				start := time.Now()
				attempts := 0
				var prev context.Context
				failure := contract.NewError(tc.kind, "", "upstream-private")
				err := o.stream.StreamToSSE(t.Context(), httptest.NewRecorder(), "chat", func(up context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
					if prev != nil && prev.Err() == nil {
						t.Error("overlapping upstream attempts")
					}
					prev = up
					attempts++
					if tc.succeed && attempts == tc.attempts {
						ch := make(chan httpx.SSEEvent, 1)
						ch <- httpx.SSEEvent{Data: "first"}
						close(ch)
						return ch, nil, nil
					}
					return nil, nil, fmt.Errorf("open: %w", failure)
				})
				if attempts != tc.attempts || prev.Err() == nil || tc.succeed != (err == nil) || !tc.succeed && !errors.Is(err, failure) {
					t.Fatalf("attempts %d: %v", attempts, err)
				}
				if d := time.Since(start); d != time.Duration(1<<(tc.attempts-1)-1)*100*time.Millisecond {
					t.Fatalf("backoff: %v", d)
				}
				spans := o.spans.Ended()
				if len(spans) != 1 || (spans[0].Status().Code == codes.Error) == tc.succeed || strings.Contains(spans[0].Status().Description, "upstream-private") {
					t.Fatalf("unsafe or duplicate result %+v", spans)
				}
				if attempts > 1 {
					if got := o.metrics(t)["gen_ai.client.retries_429"].(metricdata.Sum[int64]).DataPoints[0].Value; got != int64(attempts-1) {
						t.Fatalf("retries %d", got)
					}
				}
			})
		})
	}
}
func TestAIStreamToSSECancellationDuringBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		i := basic(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		attempts := 0
		err := i.StreamToSSE(ctx, httptest.NewRecorder(), "chat", func(up context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
			attempts++
			return nil, nil, contract.NewError(contract.KindRateLimited, "", "busy")
		})
		if attempts != 1 || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("retried canceled call: %d %v", attempts, err)
		}
	})
}

func TestAIStreamToSSERedactsProviderErrors(t *testing.T) {
	raw := "private-request-body"
	cause := errors.New(raw)
	for _, source := range []string{"open", "write", "flush"} {
		w := faultyWriter{ResponseRecorder: httptest.NewRecorder()}
		if source == "write" {
			w.writeErr = cause
		}
		if source == "flush" {
			w.flushErr = cause
		}
		err := basic(t).StreamToSSE(t.Context(), w, "chat", func(context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
			if source == "open" {
				return nil, nil, cause
			}
			ch := make(chan httpx.SSEEvent, 1)
			ch <- httpx.SSEEvent{Data: "partial"}
			close(ch)
			return ch, nil, nil
		})
		if !errors.Is(err, cause) || strings.Contains(err.Error(), raw) {
			t.Errorf("unsafe %s error or lost error identity", source)
		}
	}
}

func TestAIStreamToSSERejectsInvalidOpenAndCanceledCalls(t *testing.T) {
	i := basic(t)
	w := httptest.NewRecorder()
	if err := i.StreamToSSE(t.Context(), w, "chat", nil); err == nil {
		t.Fatal("nil opener accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var up context.Context
	open := func(attempt context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
		up = attempt
		return nil, nil, nil
	}
	if err := i.StreamToSSE(ctx, w, "chat", open); !errors.Is(err, context.Canceled) || up != nil {
		t.Fatal("called opener after cancellation")
	}
	if err := i.StreamToSSE(t.Context(), w, "chat", open); err == nil || up == nil || up.Err() == nil {
		t.Fatal("invalid stream not canceled")
	}
}

func TestAIStreamToSSEFlushCancelsLiveProviderHTTP(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	disconnected := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "token")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		select {
		case <-r.Context().Done():
			close(disconnected)
		case <-time.After(3 * time.Second):
			t.Error("upstream kept running")
		}
	}))
	defer provider.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var producer sync.WaitGroup
	writer := faultyWriter{ResponseRecorder: httptest.NewRecorder(), flushErr: io.ErrClosedPipe}
	err := basic(t).StreamToSSE(ctx, writer, "chat", func(up context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
		req, err := http.NewRequestWithContext(up, http.MethodGet, provider.URL, nil)
		if err != nil {
			return nil, nil, err
		}
		res, err := provider.Client().Do(req)
		if err != nil {
			return nil, nil, err
		}
		ch := make(chan httpx.SSEEvent)
		producer.Go(func() {
			defer close(ch)
			defer res.Body.Close()
			var token [5]byte
			if _, err := io.ReadFull(res.Body, token[:]); err != nil {
				t.Error(err)
				return
			}
			select {
			case ch <- httpx.SSEEvent{Data: string(token[:])}:
			case <-up.Done():
				return
			}
			_, _ = io.Copy(io.Discard, res.Body)
		})
		return ch, nil, nil
	})
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("stream result %v", err)
	}
	select {
	case <-disconnected:
	case <-time.After(time.Second):
		t.Error("did not abort the provider request")
	}
	producer.Wait()
}

func TestAIStreamToSSEUnwrapRespectsCapturePrompts(t *testing.T) {
	raw := "secret-provider-payload-xyz"
	for _, capture := range []bool{false, true} {
		t.Run(fmt.Sprintf("capture=%v", capture), func(t *testing.T) {
			i := basic(t, aiobs.WithCapturePrompts(capture))
			providerErr := fmt.Errorf("upstream: %w", contract.NewError(contract.KindRateLimited, "RAW_CODE", raw))
			err := i.StreamToSSE(t.Context(), httptest.NewRecorder(), "chat", func(context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
				return nil, nil, providerErr
			})
			if err == nil {
				t.Fatal("expected error")
			}
			// Walk errors.Unwrap chain just like httpx's causeChain.
			var chain strings.Builder
			for cur := err; cur != nil; cur = errors.Unwrap(cur) {
				if chain.Len() > 0 {
					chain.WriteString(" -> ")
				}
				chain.WriteString(cur.Error())
			}
			if !capture {
				if strings.Contains(chain.String(), raw) || strings.Contains(chain.String(), "RAW_CODE") {
					t.Fatalf("cause chain leaked provider error when capture=false: %q", chain.String())
				}
				if !errors.Is(err, providerErr) {
					t.Fatal("lost errors.Is identity when capture=false")
				}
				st, ok := errors.AsType[interface {
					error
					HTTPStatus() int
				}](err)
				if !ok || st.HTTPStatus() != http.StatusTooManyRequests || strings.Contains(st.Error(), raw) {
					t.Fatalf("expected sanitized HTTPStatus 429, got ok=%v st=%v", ok, st)
				}
			} else {
				if errors.Unwrap(err) == nil || !strings.Contains(chain.String(), raw) {
					t.Fatalf("expected full unwrap chain when capture=true, got %q", chain.String())
				}
			}
		})
	}
}
