package pay

import (
	"database/sql"
	"net/http"
	"sync"

	"ggo/internal/platform"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jmoiron/sqlx"
	"github.com/nats-io/nats.go"
	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc"
	"gorm.io/gorm"
)

type dbAlias = *sql.DB

var db *sql.DB                             // want `package-level stateful dependency db`
var aliasedDB dbAlias                      // want `package-level stateful dependency aliasedDB`
var multiDB, multiErr = sql.Open("x", "y") // want `package-level stateful dependency multiDB`
var pool *pgxpool.Pool                     // want `package-level stateful dependency pool`
var gdb *gorm.DB                           // want `package-level stateful dependency gdb`
var sdb *sqlx.DB                           // want `package-level stateful dependency sdb`
var hc *http.Client                        // want `package-level stateful dependency hc`
var cc *grpc.ClientConn                    // want `package-level stateful dependency cc`
var rc *redis.Client                       // want `package-level stateful dependency rc`
var uclient redis.UniversalClient          // want `package-level stateful dependency uclient`
var sm sync.Map                            // want `package-level stateful dependency sm`
var hs *httpx.Server                       // want `package-level stateful dependency hs`
var hh *host.Host                          // want `package-level stateful dependency hh`
var nc *nats.Conn                          // want `package-level stateful dependency nc`
var kc *kgo.Client                         // want `package-level stateful dependency kc`
var ec *clientv3.Client                    // want `package-level stateful dependency ec`
var cache = map[string]int{}               // want `package-level mutable map cache`
var _ = platform.Connect()                 // want `package-level var _ call initializer is not allowed`
var _ = (*http.Client)(nil)                // type conversion is allowed

func init() { // want `must not declare func init`
	_ = platform.Connect()
}

func Use() {
	_ = db
	_ = aliasedDB
	_ = multiDB
	_ = multiErr
	_ = pool
	_ = gdb
	_ = sdb
	_ = hc
	_ = cc
	_ = rc
	_ = uclient
	_ = sm
	_ = hs
	_ = hh
	_ = nc
	_ = kc
	_ = ec
	_ = cache
}
