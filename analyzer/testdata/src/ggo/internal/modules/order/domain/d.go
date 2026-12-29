package domain

import (
	_ "database/sql" // want `business domain/app must not import`
	"errors"
	_ "net/http" // want `business domain/app must not import`

	"ggo/contrib/obs/prom"                       // want `business domain/app must not import contrib package`
	_ "ggo/internal/modules/order/adapter/httpx" // want `business domain/app must not import`
	_ "ggo/internal/sdk/corpdemo"                // want `business domain/app must not import`
	_ "github.com/RunningShrimp/ggo/core/host"   // want `business domain/app must not import`
	_ "github.com/RunningShrimp/ggo/core/httpx"  // want `business domain/app must not import`
	_ "github.com/RunningShrimp/ggo/core/spi"    // want `business domain/app must not import`
	_ "github.com/RunningShrimp/ggo/kit/client"  // want `business domain/app must not import`
	_ "github.com/RunningShrimp/ggo/kit/data"    // want `business domain/app must not import`
	_ "github.com/jackc/pgx/v5/pgxpool"          // want `business domain/app must not import`
	_ "github.com/redis/go-redis/v9"             // want `business domain/app must not import`
	_ "google.golang.org/grpc"                   // want `business domain/app must not import`
)

var ErrEmpty = errors.New("empty")

func Run() { prom.Inc() }
