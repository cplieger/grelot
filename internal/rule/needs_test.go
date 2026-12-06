package rule

import "testing"

func TestNeedsDone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		needs []State
		want  bool
	}{
		{name: "no needs", want: true},
		{name: "every need done", needs: []State{Done, Done}, want: true},
		{name: "an open need", needs: []State{Done, Open}},
		{name: "a dropped need does not satisfy", needs: []State{Dropped}},
		{name: "a dropped need beside done ones", needs: []State{Done, Dropped, Done}},
		{name: "a draft need", needs: []State{Draft}},
		{name: "an unknown state", needs: []State{"gone"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NeedsDone(tc.needs); got != tc.want {
				t.Errorf("NeedsDone(%q) = %v; want %v", tc.needs, got, tc.want)
			}
		})
	}
}

// columnOf is the column of an open task owned by owner whose needs are in
// states needs.
func columnOf(owner uint64, needs ...State) Column {
	return Task{State: Open, Owner: owner, NeedsDone: NeedsDone(needs)}.Column()
}

// TestBoard_droppedNeed is the rule half of design section 10 "A dropped
// dependency" and "Unlinking a dropped task".
func TestBoard_droppedNeed(t *testing.T) {
	if got := columnOf(0, Dropped); got != ColumnWaiting {
		t.Errorf("unowned, its need dropped: %q; want waiting", got)
	}
	if got := columnOf(w1, Dropped); got != ColumnWaiting {
		t.Errorf("owned, its need dropped: %q; want waiting", got)
	}
	if got := columnOf(0); got != ColumnAvailable {
		t.Errorf("unowned, the dropped edge unlinked: %q; want available", got)
	}
	if got := columnOf(0, Open); got != ColumnWaiting {
		t.Errorf("the dropped need replaced by an open one: %q; want waiting", got)
	}
}

// TestBoard_twoWaitingOnOneDeploy is the rule half of design section 10
// "two tasks waiting on one deploy task" and of a task needing a draft
// (design 3.4).
func TestBoard_twoWaitingOnOneDeploy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deploy   State
		unowned  Column
		ownedCol Column
	}{
		{name: "the deploy is a draft", deploy: Draft, unowned: ColumnWaiting, ownedCol: ColumnWaiting},
		{name: "the deploy is open", deploy: Open, unowned: ColumnWaiting, ownedCol: ColumnWaiting},
		{name: "the deploy is done", deploy: Done, unowned: ColumnAvailable, ownedCol: ColumnQueued},
		{name: "the deploy is dropped", deploy: Dropped, unowned: ColumnWaiting, ownedCol: ColumnWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := columnOf(0, tc.deploy); got != tc.unowned {
				t.Errorf("unowned T40 = %q; want %q", got, tc.unowned)
			}
			if got := columnOf(w1, tc.deploy); got != tc.ownedCol {
				t.Errorf("T41 owned by W1 = %q; want %q", got, tc.ownedCol)
			}
		})
	}
}

// TestBoard_blockedOnUser is the column half of design section 10 "The
// @user blocking view": T31 and T32 need T90, owned by @user, and T32 also
// needs T33.
func TestBoard_blockedOnUser(t *testing.T) {
	for _, tc := range []struct {
		name     string
		t90      State
		t31, t32 Column
	}{
		{name: "T90 open", t90: Open, t31: ColumnWaiting, t32: ColumnWaiting},
		{name: "T90 done", t90: Done, t31: ColumnAvailable, t32: ColumnWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := columnOf(0, tc.t90); got != tc.t31 {
				t.Errorf("T31 = %q; want %q", got, tc.t31)
			}
			if got := columnOf(0, tc.t90, Open); got != tc.t32 {
				t.Errorf("T32 = %q; want %q", got, tc.t32)
			}
		})
	}
}
