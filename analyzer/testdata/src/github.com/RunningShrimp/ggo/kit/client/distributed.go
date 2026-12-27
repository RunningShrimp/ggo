package client

import "net/http"

type OutboundClient struct{}

func (*OutboundClient) RoundTrip(*http.Request) (*http.Response, error) { return nil, nil }
