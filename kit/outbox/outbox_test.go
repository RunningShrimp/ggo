package outbox_test

import (
	"database/sql"
	"testing"

	"github.com/RunningShrimp/ggo/kit/outbox"
)

func TestOutboxSQLStore_InvalidTableNameRejected(t *testing.T) {
	db := new(sql.DB)
	for _, bad := range []string{"", "9events", "db.table", "Order", "e-v", "x; DROP TABLE orders", "a\n"} {
		for _, opt := range []outbox.SQLStoreOption{outbox.WithTableName(bad), outbox.WithInboxTableName(bad)} {
			if _, err := outbox.NewSQLStore(outbox.WithDB(db), opt); err == nil {
				t.Errorf("accepted table %q", bad)
			}
		}
	}
	for _, opt := range []outbox.SQLStoreOption{nil, outbox.WithDB(nil), outbox.WithDialect("other"), outbox.WithDefaultMaxAttempts(0), outbox.WithTxExtractor(nil)} {
		if _, err := outbox.NewSQLStore(outbox.WithDB(db), opt); err == nil {
			t.Error("invalid option accepted")
		}
	}
	if _, err := outbox.NewSQLStore(); err == nil {
		t.Fatal("missing DB")
	}
	if _, err := outbox.NewSQLStore(outbox.WithDB(db), outbox.WithTableName("_events_1"), outbox.WithInboxTableName("receipts")); err != nil {
		t.Fatal(err)
	}
}
