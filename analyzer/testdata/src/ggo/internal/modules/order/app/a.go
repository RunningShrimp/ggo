package app

import (
	"context"
	_ "database/sql" // want `business domain/app must not import`
	_ "net/http"     // want `business domain/app must not import`

	_ "ggo/contrib/obs/prom"                     // want `business domain/app must not import contrib package`
	_ "ggo/internal/modules/order/adapter/httpx" // want `business domain/app must not import`
	"ggo/internal/modules/order/domain"
	_ "ggo/internal/sdk/corpdemo"               // want `business domain/app must not import`
	_ "github.com/RunningShrimp/ggo/core/host"  // want `business domain/app must not import`
	_ "github.com/RunningShrimp/ggo/core/httpx" // want `business domain/app must not import`
	"github.com/RunningShrimp/ggo/core/spi"
	_ "github.com/RunningShrimp/ggo/kit/client" // want `business domain/app must not import`
	_ "github.com/RunningShrimp/ggo/kit/data"   // want `business domain/app must not import`
	_ "github.com/jackc/pgx/v5/pgxpool"         // want `business domain/app must not import`
	_ "github.com/redis/go-redis/v9"            // want `business domain/app must not import`
	_ "google.golang.org/grpc"                  // want `business domain/app must not import`
)

func Execute(ctx context.Context, _ spi.TxManager) error {
	_ = ctx
	return domain.ErrEmpty
}
