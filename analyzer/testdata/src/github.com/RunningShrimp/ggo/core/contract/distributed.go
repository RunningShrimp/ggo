package contract

import "context"

type AuthPolicy uint8

const (
	PolicyUnset AuthPolicy = iota
	PolicyPublic
	PolicyRequireAuth
	PolicyRequirePerm
)

type Error struct{}

func NewError(string) *Error            { return nil }
func (e *Error) WithCause(error) *Error { return e }
func (e *Error) WithHint(string) *Error { return e }
func (e *Error) Error() string          { return "" }

func ClearPrincipal(ctx context.Context) context.Context { return ctx }
