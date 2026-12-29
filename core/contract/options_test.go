package contract_test

import (
	"errors"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
)

func TestApplyOptionsStopsBeforeInvalidMutation(t *testing.T) {
	type opt func(*int) error
	set := func(n *int) { *n++ }
	good := contract.CheckedOption(true, "", set)
	sentinel := errors.New("stop")
	var n int
	if err := contract.ApplyOptions(&n, []opt{good, func(*int) error { return sentinel }, good}, "nil option"); !errors.Is(err, sentinel) || n != 1 {
		t.Fatal(n, err)
	}
	if err := contract.ApplyOptions(&n, []opt{nil, good}, "nil option"); err == nil || err.Error() != "nil option" || n != 1 {
		t.Fatal(n, err)
	}
	if err := contract.ApplyOptions(&n, []opt{contract.CheckedOption(false, "bad", set), good}, "nil option"); err == nil || err.Error() != "bad" || n != 1 {
		t.Fatal(n, err)
	}
}
