package pgxdata

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

type txProbe struct{ *fakePool }

func (p txProbe) Insert(ctx context.Context, key string) error {
	entry, ok := ctx.Value(txKey{}).(txEntry)
	if !ok {
		return errors.New("write outside transaction")
	}
	_, err := entry.tx.Exec(ctx, "insert "+key)
	return err
}

// Replay the transaction commands recorded by the fake pgx driver.
func (p txProbe) Exists(_ context.Context, key string) (bool, error) {
	for _, tx := range p.txs {
		if tx.rolled == tx.committed {
			return false, errors.New("missing or contradictory transaction settlement")
		}
		if tx.rolled {
			continue
		}
		var saved, found bool
		for _, stmt := range tx.execs {
			switch {
			case stmt == "insert "+key:
				found = true
			case strings.HasPrefix(stmt, "SAVEPOINT "):
				saved = found
			case strings.HasPrefix(stmt, "ROLLBACK TO SAVEPOINT "):
				found = saved
			}
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

func TestManagerSPI(t *testing.T) {
	newManager := func(t *testing.T, pool *fakePool) *Manager {
		m, err := New(withPool(pool))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	spitest.TestTxManager(t, func(t *testing.T) (spi.TxManager, spitest.TxProbe) {
		pool := new(fakePool)
		return newManager(t, pool), txProbe{pool}
	})
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component { return newManager(t, new(fakePool)) })
}
