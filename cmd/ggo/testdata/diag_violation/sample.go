package sample

import (
	"log/slog"
	"net/http"

	"github.com/RunningShrimp/ggo/core"
)

func F(err error) error {
	if err != nil {
		slog.Error("err")
		return err
	}
	return nil
}

func G(r *core.Router, h http.Handler) {
	core.Raw(r, "GET", "/test", h)
}
