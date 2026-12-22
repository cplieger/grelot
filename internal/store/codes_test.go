package store

import (
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

func TestCodeSpecs(t *testing.T) {
	want := map[errcode.Code]int{
		"identity_holds_work": http.StatusConflict, "reservation_held": http.StatusConflict, "leases_pending": http.StatusServiceUnavailable,
		"name_held": http.StatusConflict, "post_not_sender": http.StatusForbidden,
		"retract_window_closed": http.StatusConflict,
		"root_unknown":          http.StatusNotFound, "root_kind_mismatch": http.StatusBadRequest, "root_elsewhere": http.StatusBadRequest,
		"poll_closed": http.StatusConflict, "poll_unreached": http.StatusForbidden, "poll_choice_unknown": http.StatusBadRequest,
		"poll_voted": http.StatusConflict, "replace_removed": http.StatusConflict, "replace_poll": http.StatusConflict,
		"cursor_reader_mismatch": http.StatusBadRequest, "identity_has_delegates": http.StatusConflict,
	}
	details := map[errcode.Code]reflect.Type{
		"root_kind_mismatch": reflect.TypeFor[RootDetail](), "poll_closed": reflect.TypeFor[ClosedDetail](),
		"poll_choice_unknown": reflect.TypeFor[OptionsDetail](), "poll_voted": reflect.TypeFor[BallotDetail](),
	}
	specs := CodeSpecs()
	if got := slices.Sorted(maps.Keys(specs)); !slices.Equal(got, slices.Sorted(maps.Keys(want))) {
		t.Fatalf("CodeSpecs = %v, want %v", got, slices.Sorted(maps.Keys(want)))
	}
	for code, spec := range specs {
		if !code.Valid() || spec.Status != want[code] || !spec.NoEffect || spec.Remediation == "" {
			t.Errorf("%s: %+v, want status %d with no effect and a remediation", code, spec, want[code])
		}
		if spec.Detail != details[code] {
			t.Errorf("%s: detail %v, want %v", code, spec.Detail, details[code])
		}
	}
}

// TestOwnersCoverEverySentinel holds the owners together to the
// package's Err* vars, so a sentinel added without a code fails here.
func TestOwnersCoverEverySentinel(t *testing.T) {
	all := &httpwire.Owner{
		Name:      "store",
		Sentinels: map[string]error{},
		Types:     map[string]reflect.Type{},
		Through:   map[string]string{},
		Outside: map[string]string{
			"ErrNameMismatch":     "the transfer handler answers it as a field error on id",
			"ErrNotDraft":         "the task update handler answers it as a field error on revisit",
			"ErrReplacePoll":      "the posts replace handler answers it, outside the announcements row's union",
			"ErrChoiceNotBallot":  "the replace handler answers it as a field error on choice",
			"ErrHandleRename":     "the me update handler answers it as a field error on name",
			"ErrDelegateTransfer": "the transfer handler answers it as a field error on name",
		},
	}
	for _, o := range []*httpwire.Owner{RowOwner, CursorOwner, FeedOwner, RemovalOwner, ReplaceOwner, RootOwner, PollOwner, NameOwner, ReservationOwner, IdentityOwner, AgentsOwner, DelegatesOwner} {
		maps.Copy(all.Sentinels, o.Sentinels)
		maps.Copy(all.Types, o.Types)
		maps.Copy(all.Through, o.Through)
		all.Codes = append(all.Codes, o.Codes...)
	}
	all.Sentinels["ErrNameMismatch"] = ErrNameMismatch
	all.Sentinels["ErrNotDraft"] = ErrNotDraft
	all.Sentinels["ErrReplacePoll"] = ErrReplacePoll
	all.Sentinels["ErrChoiceNotBallot"] = ErrChoiceNotBallot
	all.Sentinels["ErrHandleRename"] = ErrHandleRename
	all.Sentinels["ErrDelegateTransfer"] = ErrDelegateTransfer
	httpwiretest.Sentinels(t, all)
}

func TestReservationHeldNamesItsHolder(t *testing.T) {
	until := time.Date(2026, 12, 14, 15, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		want string
		err  ReservationHeldError
	}{
		{
			name: "alone",
			err:  ReservationHeldError{Path: "/workspace/lib/a.go", Holder: "lib-dev", Expires: until, Reason: "editing", ID: 4},
			want: `/workspace/lib/a.go is reserved by @lib-dev until 2026-12-14T15:30:00Z for "editing" (reservation 4)`,
		},
		{
			name: "for a task",
			err:  ReservationHeldError{Path: "/workspace/lib/a.go", Holder: "lib-dev", Expires: until, Reason: "retry", ID: 4, Task: 31},
			want: `/workspace/lib/a.go is reserved by @lib-dev until 2026-12-14T15:30:00Z for T31 "retry" (reservation 4)`,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := ReservationOwner.Codes[0].Answer(&c.err, until)
			if got.Code != codeReservationHeld || got.Message != c.want {
				t.Errorf("the answer is %s %q, want %s %q", got.Code, got.Message, codeReservationHeld, c.want)
			}
		})
	}
}
