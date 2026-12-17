package server

import (
	"reflect"
	"testing"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// TestSharedBounds keeps each wire bound equal to the bound its owner
// enforces, since internal/wire imports neither.
func TestSharedBounds(t *testing.T) {
	if wire.MaxID != ids.Max {
		t.Errorf("wire.MaxID = %d, want ids.Max %d", wire.MaxID, ids.Max)
	}
	if _, hi := wire.OptionKey("").Bytes(); hi != rule.MaxOptionBytes {
		t.Errorf("wire.OptionKey bound %d, want rule.MaxOptionBytes %d", hi, rule.MaxOptionBytes)
	}
}

func TestWhereOf(t *testing.T) {
	if got := whereOf(nil); got != nil {
		t.Errorf("whereOf(nil) = %+v, want nil", got)
	}
	w := &wire.Where{Machine: "m:1", Environment: "e:2", Checkouts: wire.Checkouts{{Repo: "/workspace/grelot", ID: "c:3", Remote: "r:4"}}}
	want := &store.Where{Machine: "m:1", Environment: "e:2", Checkouts: []store.Checkout{{Repo: "/workspace/grelot", ID: "c:3", Remote: "r:4"}}}
	if got := whereOf(w); !reflect.DeepEqual(got, want) {
		t.Errorf("whereOf = %+v, want %+v", got, want)
	}
}
