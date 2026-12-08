// Package pay exercises GGO003 alone: package-level stateful dependencies and
// init declarations inside a business module.
package pay

import (
	"database/sql"

	"ggo/internal/platform"
)

var db *sql.DB // want `package-level stateful dependency db`

func init() { // want `must not declare func init`
	_ = platform.Connect()
}

// Use keeps db referenced so the fixture type-checks.
func Use() {
	_ = db
}
