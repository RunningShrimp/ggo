package river

import "context"

type Client struct{}

func (*Client) InsertTx(context.Context, any, any) error { return nil }
