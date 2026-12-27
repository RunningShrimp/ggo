package connecttransport

import (
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"net/http"
)

type Adapter struct{}
type Option struct{}
type ProcedurePolicy struct {
	Policy contract.AuthPolicy
	Perm   string
}

func New(...Option) (*Adapter, error)                                                     { return nil, nil }
func WithProcedurePolicy(string, ProcedurePolicy) Option                                  { return Option{} }
func (*Adapter) Mount(*httpx.Server, string, http.Handler, ...httpx.EndpointOption) error { return nil }
