package grpctransport

import (
	"github.com/RunningShrimp/ggo/core/contract"
	"google.golang.org/grpc"
)

type Option struct{}
type Transport struct{}

func New(...Option) (*Transport, error) { return nil, nil }
func (*Transport) Server() *grpc.Server { return nil }

type MethodPolicy struct {
	Policy contract.AuthPolicy
	Perm   string
}

func WithRegister(func(*grpc.Server)) Option       { return Option{} }
func WithMethodPolicy(string, MethodPolicy) Option { return Option{} }
