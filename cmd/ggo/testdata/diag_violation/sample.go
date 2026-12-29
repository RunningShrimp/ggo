package sample

import (
	"log/slog"
	"net/http"

	"github.com/RunningShrimp/ggo/core/httpx"
)

func F(err error) error {
	if err != nil {
		slog.Error("err", "err", err)
		return err
	}
	return nil
}

func G(r httpx.Router, h http.Handler) {
	r.Raw("GET", "/test", h)
}
