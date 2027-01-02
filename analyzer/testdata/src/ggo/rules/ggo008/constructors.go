package constructors

import "context"

type widget struct{}

type WidgetOption func(*widget) error

type BadOpt func(*widget)
type BadOpt2 func(*widget, int) error

func New(opts ...WidgetOption) (*widget, error) { return &widget{}, nil }

func NewGood(opts ...WidgetOption) (*widget, error) { return &widget{}, nil }

func NewGoodCtx(ctx context.Context, opts ...WidgetOption) (*widget, error) {
	return &widget{}, nil
}

func NewBadOpt(opts ...BadOpt) (*widget, error) { // want `constructor NewBadOpt returns error without functional options`
	return &widget{}, nil
}

func NewBadOpt2(opts ...BadOpt2) (*widget, error) { // want `constructor NewBadOpt2 returns error without functional options`
	return &widget{}, nil
}

func NewBad(db string, n int) (*widget, error) { // want `constructor NewBad returns error without functional options`
	return &widget{}, nil
}

func OpenBad(dsn string) (*widget, error) { // want `constructor OpenBad returns error without functional options`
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

// ggo:allow GGO008 — sanctioned fixture
func NewExempt(db string) (*widget, error) { return &widget{}, nil }

// ggo:allow GGO009 — wrong rule id must not exempt GGO008
func NewWrongRule(db string) (*widget, error) { // want `constructor NewWrongRule returns error without functional options`
	return &widget{}, nil
}
