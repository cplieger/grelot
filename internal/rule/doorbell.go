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
// Delivery.Woken. Seqs increase in commit order; 0 is ErrBadCall. A seq
// the last read already covered changes nothing, since an inbox read may
// return a delivery before the commit's AfterCommit reports it.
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

// Recheck records the re-signal after a commit whose outcome is unknown
// (ErrCommitUnknown): wake is the highest wake-eligible delivery seq the
// recheck found committed to the agent, 0 for none. Only what it found can
// owe a ring, so a rolled-back or quiet-only commit spends nothing, and the
// re-signal never re-arms: one ring until the next read, however many
// waiters ask.
func (d *Doorbell) Recheck(wake uint64) {
	d.wake = max(d.wake, wake)
}
