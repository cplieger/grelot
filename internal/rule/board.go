package rule

// Column is a task's board column. It is derived from
// the row on every read, never stored.
type Column string

// The six columns, in precedence order.
const (
	ColumnDrafts     Column = "drafts"
	ColumnClosed     Column = "closed"
	ColumnWaiting    Column = "waiting"
	ColumnInProgress Column = "in_progress"
	ColumnQueued     Column = "queued"
	ColumnAvailable  Column = "available"
)

// Values lists every Column, in the order the document does.
func (Column) Values() []string {
	return []string{string(ColumnDrafts), string(ColumnClosed), string(ColumnWaiting), string(ColumnInProgress), string(ColumnQueued), string(ColumnAvailable)}
}

// Columns returns the columns in precedence order, a new slice per call.
func Columns() []Column {
	return []Column{
		ColumnDrafts, ColumnClosed, ColumnWaiting,
		ColumnInProgress, ColumnQueued, ColumnAvailable,
	}
}

// Column returns the first column in precedence order whose row t matches,
// so every task is in exactly one. Available is the API's ready.
func (t Task) Column() Column {
	switch {
	case t.State == Draft:
		return ColumnDrafts
	case t.State != Open:
		return ColumnClosed
	case !t.NeedsDone:
		return ColumnWaiting
	case t.Owner != 0 && t.Current:
		return ColumnInProgress
	case t.Owner != 0:
		return ColumnQueued
	}
	return ColumnAvailable
}

// CurrentMark reports whether t shows the "current" mark: its owner's
// current task waiting on an unfinished need.
func (t Task) CurrentMark() bool {
	return t.Column() == ColumnWaiting && t.Owner != 0 && t.Current
}

// Remaining reports whether t counts once in "tasks remaining": every open
// task, whatever its column, and no draft.
func (t Task) Remaining() bool {
	return t.State == Open
}

// Claimed reports whether t is owned and open; it spans Waiting, Queued
// and In progress.
func (t Task) Claimed() bool {
	return t.State == Open && t.Owner != 0
}

// NeedsDone reports whether every need, given by its state, is done. A
// dropped or draft need never satisfies.
func NeedsDone(needs []State) bool {
	for _, s := range needs {
		if s != Done {
			return false
		}
	}
	return true
}
