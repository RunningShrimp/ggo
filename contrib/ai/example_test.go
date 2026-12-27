package aiobs_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"time"

	"github.com/RunningShrimp/ggo/contrib/ai"
	"github.com/RunningShrimp/ggo/core/httpx"
)

func ExampleInstrumentor_StreamToSSE() {
	// An application normally injects its own meter and tracer providers.
	i, err := aiobs.NewInstrumentor(aiobs.WithMaxRetries(1))
	if err != nil {
		panic(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	w := httptest.NewRecorder()
	err = i.StreamToSSE(ctx, w, "chat-small", func(up context.Context) (<-chan httpx.SSEEvent, func() aiobs.Usage, error) {
		// This finite example already has the decoded event. A live client
		// must pass up to its HTTP request and close its own channel.
		if err := up.Err(); err != nil {
			return nil, nil, err
		}
		events := make(chan httpx.SSEEvent, 1)
		events <- httpx.SSEEvent{Event: "delta", Data: "Hello"}
		close(events)
		return events, func() aiobs.Usage {
			return aiobs.Usage{System: "local", InputTokens: 3, OutputTokens: 1}
		}, nil
	})
	if err != nil {
		panic(err)
	}
	fmt.Print(w.Body.String())
	// Output:
	// event: delta
	// data: Hello
}
