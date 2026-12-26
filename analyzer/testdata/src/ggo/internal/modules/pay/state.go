package pay

import (
	"database/sql"
	"net/http"

	"ggo/internal/platform"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jmoiron/sqlx"
	"github.com/redis/go-redis/v9"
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
var cache = map[string]int{}               // want `package-level mutable map cache`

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
	_ = cache
}
