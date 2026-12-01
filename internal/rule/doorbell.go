package rule

import "fmt"

// Doorbell is one agent's /v1/events/wait state (design section 5,
// "Events"): a waiting agent is woken at most once until its next inbox
// read, and only by a wake-eligible delivery that read has not covered.
// The zero value has nothing delivered and is armed.
type Doorbell struct {
	read uint64
	wake uint64
	rung bool
}

// Deliver records the committed delivery seq to the agent, woken being its
// Delivery.Woken. AfterCommit reports seqs in commit order; 0 is
// ErrBadCall. A seq the last read already covered changes nothing, since
// an inbox read may return a delivery before the commit's AfterCommit
// reports it. The re-signal after a commit whose outcome is unknown
// (ErrCommitUnknown) records the highest wake-eligible delivery its
// recheck found committed the same way, and records nothing when it found
// none, so a seq may repeat or fall below one already recorded: only a
// committed delivery can owe a ring, and a delivery never re-arms the
// doorbell.
func (d *Doorbell) Deliver(seq uint64, woken bool) error {
	if seq == 0 {
		return fmt.Errorf("%w: delivery seq 0", ErrBadCall)
	}
	if woken {
		d.wake = max(d.wake, seq)
	}
	return nil
}

// Ring reports whether a waiting agent is woken now, and spends the ring
// when it is. The caller asks only for an agent that is waiting, so an
// agent that is not is sent nothing and keeps any ring it is owed.
func (d *Doorbell) Ring() bool {
	if d.rung || d.wake <= d.read {
		return false
	}
	d.rung = true
	return true
}

// Read records an inbox read that returned every delivery through seq
// through, and re-arms the doorbell: the next ring is owed only when a
// wake-eligible delivery past through is outstanding. The read watermark
// never moves back.
func (d *Doorbell) Read(through uint64) {
	d.read = max(d.read, through)
	d.rung = false
}
