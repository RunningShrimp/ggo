package grpctransport

import (
	"github.com/RunningShrimp/ggo/core/contract"
	"google.golang.org/grpc"
)

type Option struct{}

func New(...Option) {}

type MethodPolicy struct {
	Policy contract.AuthPolicy
	Perm   string
}

func WithRegister(func(*grpc.Server)) Option       { return Option{} }
func WithMethodPolicy(string, MethodPolicy) Option { return Option{} }
