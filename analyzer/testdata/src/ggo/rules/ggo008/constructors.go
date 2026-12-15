// Package constructors exercises GGO008 alone: exported constructors that
// return error must use functional options.
package constructors

import "context"

type widget struct{}

type WidgetOption func(*widget)

func NewGood(opts ...WidgetOption) (*widget, error) { return &widget{}, nil }

func NewGoodCtx(ctx context.Context, opts ...WidgetOption) (*widget, error) {
	return &widget{}, nil
}

func NewBad(db string, n int) (*widget, error) { // want `constructor NewBad returns error without functional options`
	return &widget{}, nil
}

func NewCfg(cfg widget) (*widget, error) { // want `constructor NewCfg returns error without functional options`
	return &widget{}, nil
}

func NewMany(ids ...string) (*widget, error) { // want `constructor NewMany returns error without functional options`
	return &widget{}, nil
}

func NewMixed(x int, opts ...WidgetOption) (*widget, error) { // want `constructor NewMixed returns error without functional options`
	return &widget{}, nil
}

func NewNoOpts() (*widget, error) { // want `constructor NewNoOpts returns error without functional options`
	return &widget{}, nil
}

func NewLite(x int) *widget { return &widget{} }

//ggo:allow GGO008 — sanctioned fixture
func NewExempt(db string) (*widget, error) { return &widget{}, nil }
