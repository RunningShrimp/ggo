package recipes

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	business "github.com/RunningShrimp/ggo/examples/recipes/contract"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"
	"github.com/restatedev/sdk-go/server"
)

func submitReceipt(ctx context.Context, c *ingress.Client) (bool, error) {
	in, err := envelope(ctx)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return ingress.Service[business.WorkflowEnvelope, bool](c, "Receipts", "Send").Request(ctx, in,
		restate.WithIdempotencyKey(in.IdempotencyKey),
		restate.WithHeaders(map[string]string{"traceparent": in.TraceParent}))
}

func restateError(err error) error {
	if err == nil {
		return nil
	}
	kind, terminal := failure(err)
	safe := errors.New(kind.DefaultCode())
	status := restate.WithErrorCode(restate.Code(kind.HTTPStatus()))
	if terminal {
		return restate.ToTerminalError(safe, status)
	}
	return restate.ToRetryableError(safe, status)
}

func receiptHandler(
	authorizeAndSend func(context.Context, string) error,
) restate.ServiceHandlerFn[business.WorkflowEnvelope, bool] {
	return func(ctx restate.Context, in business.WorkflowEnvelope) (bool, error) {
		if err := validate(in); err != nil {
			return false, restateError(err)
		}
		r := ctx.Request()
		badReq := r == nil || r.Headers == nil ||
			r.IdempotencyKey != in.IdempotencyKey ||
			r.Headers.Get("traceparent") != in.TraceParent
		if badReq {
			return false, restateError(contract.NewError(contract.KindInvalidArgument, "", "ingress mismatch"))
		}
		return restate.Run(ctx, func(run restate.RunContext) (bool, error) {
			work, cancel := context.WithTimeout(restore(run, in), 5*time.Second)
			defer cancel()
			err := authorizeAndSend(work, in.IdempotencyKey)
			return err == nil, restateError(err)
		}, restate.WithMaxRetryAttempts(3), restate.WithMaxRetryDuration(30*time.Second))
	}
}

// Only the authenticated Restate runtime may invoke this endpoint. The
// supplied function must reauthorize the subject and deduplicate by key.
func mountRestate(s *httpx.Server, authorizeAndSend func(context.Context, string) error) error {
	if authorizeAndSend == nil {
		return errors.New("receipt action required")
	}
	service := restate.NewService("Receipts").Handler("Send", restate.NewServiceHandler(receiptHandler(authorizeAndSend)))
	handler, err := server.NewRestate().Bidirectional(false).Bind(service).Handler()
	if err != nil {
		return err
	}
	// The SDK routes using RequestURI. StripPrefix updates only URL.Path.
	mounted := http.StripPrefix("/restate", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := contract.PrincipalFromContext(r.Context()); !ok || p.Subject != "restate-runtime" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		req := r.Clone(r.Context())
		req.RequestURI = req.URL.RequestURI()
		req.Header.Del("Authorization")
		req.Header.Del("Cookie")
		handler.ServeHTTP(w, req)
	}))
	s.Mount("/restate/", mounted, httpx.RequireAuth())
	return nil
}
