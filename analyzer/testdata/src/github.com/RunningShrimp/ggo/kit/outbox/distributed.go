package outbox

import "context"

type Record struct{}
type Store interface {
	Enqueue(context.Context, Record) error
}
