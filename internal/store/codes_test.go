package store

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

func TestCodeSpecs(t *testing.T) {
	want := map[errcode.Code]int{
		"identity_holds_work": http.StatusConflict, "leases_pending": http.StatusServiceUnavailable,
		"name_held": http.StatusConflict, "post_not_sender": http.StatusForbidden,
		"retract_window_closed": http.StatusConflict, "task_thread": http.StatusConflict,
	}
	specs := CodeSpecs()
	if got := slices.Sorted(maps.Keys(specs)); !slices.Equal(got, slices.Sorted(maps.Keys(want))) {
		t.Fatalf("CodeSpecs = %v, want %v", got, slices.Sorted(maps.Keys(want)))
	}
	for code, spec := range specs {
		if !code.Valid() || spec.Status != want[code] || !spec.NoEffect || spec.Remediation == "" {
			t.Errorf("%s: %+v, want status %d with no effect and a remediation", code, spec, want[code])
		}
	}
}

// TestOwnersCoverEverySentinel holds the owners together to the
// package's Err* vars, so a sentinel added without a code fails here.
func TestOwnersCoverEverySentinel(t *testing.T) {
	all := &httpwire.Owner{
		Name:      "store",
		Sentinels: map[string]error{},
		Outside: map[string]string{
			"ErrNameMismatch": "the transfer handler answers it as a field error on id",
			"ErrNotDraft":     "the task update handler answers it as a field error on revisit",
		},
	}
	for _, o := range []*httpwire.Owner{RowOwner, FeedOwner, RemovalOwner, IdentityOwner, AgentsOwner} {
		maps.Copy(all.Sentinels, o.Sentinels)
		all.Codes = append(all.Codes, o.Codes...)
	}
	all.Sentinels["ErrNameMismatch"] = ErrNameMismatch
	all.Sentinels["ErrNotDraft"] = ErrNotDraft
	httpwiretest.Sentinels(t, all)
}
