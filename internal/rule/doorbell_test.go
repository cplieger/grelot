package rule

import (
	"errors"
	"testing"
)

// step is one event in a doorbell's life: a delivery (seq, woken), a
// wait asking whether to ring (ring set, want its answer), an inbox read
// through seq (read set), or the re-signal after an uncertain commit
// finding seq as the highest committed wake-eligible delivery (recheck set).
type step struct {
	seq     uint64
	woken   bool
	ring    bool
	want    bool
	read    bool
	recheck bool
}

func deliver(seq uint64, woken bool) step { return step{seq: seq, woken: woken} }
func ring(want bool) step                 { return step{ring: true, want: want} }
func read(through uint64) step            { return step{read: true, seq: through} }
func recheck(wake uint64) step            { return step{recheck: true, seq: wake} }

// TestDoorbell is the rule half of design section 10 "Live updates" cases
// 1, 3 and 4, and section 5 "Events".
func TestDoorbell(t *testing.T) {
	tests := []struct {
		name  string
		steps []step
	}{
		{
			name:  "a fresh doorbell rings for nothing",
			steps: []step{ring(false)},
		},
		{
			name:  "a wake-eligible delivery rings a waiting agent",
			steps: []step{deliver(1, true), ring(true)},
		},
		{
			name:  "a wait already parked rings once the delivery commits",
			steps: []step{ring(false), deliver(1, true), ring(true)},
		},
		{
			name: "at most one wake until the next inbox read, however many posts arrive",
			steps: []step{
				deliver(1, true), ring(true),
				deliver(2, true), ring(false),
				deliver(3, true), deliver(4, true), ring(false),
			},
		},
		{
			name:  "a quiet delivery never rings",
			steps: []step{deliver(1, false), ring(false), deliver(2, false), ring(false)},
		},
		{
			name: "a read covering every wake-eligible delivery re-arms",
			steps: []step{
				deliver(1, true), ring(true), read(1), ring(false),
				deliver(2, true), ring(true),
			},
		},
		{
			name: "a quiet started delivery after the read is kept unread and rings nothing",
			steps: []step{
				deliver(1, true), ring(true), read(1),
				deliver(2, false), ring(false), ring(false),
				deliver(3, true), ring(true),
			},
		},
		{
			name: "a read returning while a newer wake-eligible delivery is unread wakes again",
			steps: []step{
				deliver(1, true), ring(true), deliver(2, true), read(1), ring(true), ring(false),
			},
		},
		{
			name: "a newer quiet delivery left unread does not hold the ring",
			steps: []step{
				deliver(1, true), deliver(2, false), ring(true), read(1), ring(false),
			},
		},
		{
			name: "a read that covers nothing new still re-arms an owed ring",
			steps: []step{
				deliver(1, true), deliver(2, true), ring(true), read(1), ring(true),
				read(1), ring(true), read(2), ring(false),
			},
		},
		{
			name: "an agent not waiting is sent nothing, and its read clears what it was owed",
			steps: []step{
				deliver(1, true), deliver(2, false), deliver(3, true), read(3), ring(false),
			},
		},
		{
			name:  "an agent that starts waiting with wake-eligible mail unread rings at once",
			steps: []step{deliver(1, true), deliver(2, false), ring(true)},
		},
		{
			name: "an older read watermark never moves the read back",
			steps: []step{
				deliver(1, true), deliver(2, true), read(2), read(1), ring(false),
			},
		},
		{
			name: "an inbox read that returns a delivery before its AfterCommit reports it owes no ring",
			steps: []step{
				read(5), deliver(5, true), ring(false),
				deliver(6, true), ring(true),
			},
		},
		{
			name: "a re-signal after a rolled-back post spends no wake, and the next real post rings",
			steps: []step{
				deliver(1, true), ring(true), read(1),
				recheck(1), ring(false), ring(false),
				deliver(2, true), ring(true),
			},
		},
		{
			name: "a re-signal after a committed post rings one of two waiting calls",
			steps: []step{
				deliver(1, true), ring(true), read(1),
				recheck(2), ring(true), ring(false),
				read(2), ring(false),
			},
		},
		{
			name: "a re-signal after a quiet-only commit rings nothing",
			steps: []step{
				recheck(0), ring(false), ring(false),
				deliver(2, true), ring(true),
			},
		},
		{
			name: "a re-signal never adds a second wake before the next read",
			steps: []step{
				deliver(1, true), ring(true),
				recheck(2), ring(false), recheck(2), ring(false),
				read(2), ring(false),
			},
		},
		{
			name: "a re-signal finding only deliveries the last read covered rings nothing",
			steps: []step{
				deliver(1, true), deliver(2, true), read(2), recheck(2), ring(false),
			},
		},
		{
			name: "a re-signal never lowers what a committed delivery already owes",
			steps: []step{
				deliver(1, true), deliver(3, true), recheck(1), ring(true),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var d Doorbell
			for i, s := range tt.steps {
				switch {
				case s.ring:
					if got := d.Ring(); got != s.want {
						t.Errorf("step %d: Ring() = %v, want %v", i, got, s.want)
					}
				case s.read:
					d.Read(s.seq)
				case s.recheck:
					d.Recheck(s.seq)
				default:
					if err := d.Deliver(s.seq, s.woken); err != nil {
						t.Fatalf("step %d: Deliver(%d, %v) = %v", i, s.seq, s.woken, err)
					}
				}
			}
		})
	}
}

func TestDoorbell_Deliver_badCall(t *testing.T) {
	tests := []struct {
		name  string
		read  uint64
		seq   uint64
		woken bool
	}{
		{name: "seq zero", seq: 0, woken: true},
		{name: "quiet seq zero", seq: 0},
		{name: "seq zero after a read", read: 5, seq: 0, woken: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var d Doorbell
			d.Read(tt.read)
			if err := d.Deliver(tt.seq, tt.woken); !errors.Is(err, ErrBadCall) {
				t.Errorf("Deliver(%d, %v) after Read(%d) = %v, want ErrBadCall", tt.seq, tt.woken, tt.read, err)
			}
			if d.Ring() {
				t.Errorf("a refused delivery rang the doorbell")
			}
		})
	}
}

// TestDoorbell_Deliver_covered: an inbox read can return a delivery before
// the post's AfterCommit reports it, so a covered seq is normal traffic.
func TestDoorbell_Deliver_covered(t *testing.T) {
	tests := []struct {
		name  string
		read  uint64
		seq   uint64
		woken bool
	}{
		{name: "a delivery the last read already covered", read: 5, seq: 5, woken: true},
		{name: "a delivery below the read watermark", read: 5, seq: 3, woken: true},
		{name: "a quiet delivery below the read watermark", read: 5, seq: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var d Doorbell
			d.Read(tt.read)
			if err := d.Deliver(tt.seq, tt.woken); err != nil {
				t.Errorf("Deliver(%d, %v) after Read(%d) = %v, want nil", tt.seq, tt.woken, tt.read, err)
			}
			if d.Ring() {
				t.Errorf("a covered delivery rang the doorbell")
			}
		})
	}
}
