// Test files are inside GGO003 scope since the V-3 ruling (2026-12-13); the
// ggo:allow comment marks sanctioned exemptions (see AGENTS.md V-3).
package pay

import "database/sql"

var testDB *sql.DB // want `package-level stateful dependency testDB`

func init() { // want `must not declare func init`
	_ = registerStub()
}

func registerStub() string { return "stub" }

func init() { // ggo:allow GGO003 — sanctioned test-only stub
	_ = registerExempt()
}

func registerExempt() string { return "exempt" }

var exemptDB *sql.DB              // ggo:allow GGO003 — sanctioned test-only fixture
var inlineCannotCarryOver *sql.DB // want `package-level stateful dependency inlineCannotCarryOver`
// ggo:allow GGO003
var noReasonDB *sql.DB // want `package-level stateful dependency noReasonDB`
// ggo:allow GGO003 —
var punctReasonDB *sql.DB // want `package-level stateful dependency punctReasonDB`

// UseTest keeps the test fixtures referenced so the file type-checks.
func UseTest() {
	_ = testDB
	_ = exemptDB
	_ = inlineCannotCarryOver
	_ = noReasonDB
	_ = punctReasonDB
}
