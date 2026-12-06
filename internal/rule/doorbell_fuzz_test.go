package rule

import "testing"

// FuzzDoorbell checks design section 5 "Events" against a log of every
// delivery: a ring happens exactly when the agent is owed one (a
// wake-eligible delivery past its last read, and no ring since that
// read), quiet deliveries never change an answer, and a re-signal that
// finds only committed deliveries never changes one either.
func FuzzDoorbell(f *testing.F) {
	f.Add([]byte{0x01, 0x02, 0x03, 0x01, 0x02})
	f.Add([]byte{0x00, 0x01, 0x02, 0x05, 0x02, 0x01, 0x02})
	f.Add([]byte{0x01, 0x01, 0x00, 0x09, 0x02, 0x00, 0x02})
	f.Fuzz(func(t *testing.T, ops []byte) {
		var d, woken Doorbell
		var seq, read uint64
		var wakes []uint64
		rung := false
		for i, op := range ops {
			switch op % 3 {
			case 0, 1:
				seq++
				w := op%3 == 1
				if err := d.Deliver(seq, w); err != nil {
					t.Fatalf("op %d: Deliver(%d, %v) = %v", i, seq, w, err)
				}
				if w {
					wakes = append(wakes, seq)
					if err := woken.Deliver(seq, true); err != nil {
						t.Fatalf("op %d: Deliver(%d, true) = %v", i, seq, err)
					}
				}
			case 2:
				if op&0x80 != 0 && seq > 0 {
					read = max(read, uint64(op>>3)%(seq+1))
					d.Read(read)
					woken.Read(read)
					rung = false
					continue
				}
				if op&0x40 != 0 && len(wakes) > 0 {
					found := wakes[int(op>>3)%len(wakes)]
					if err := d.Deliver(found, true); err != nil {
						t.Fatalf("op %d: re-signal Deliver(%d, true) = %v", i, found, err)
					}
					if err := woken.Deliver(found, true); err != nil {
						t.Fatalf("op %d: re-signal Deliver(%d, true) = %v", i, found, err)
					}
				}
				owed := !rung && len(wakes) > 0 && wakes[len(wakes)-1] > read
				got := d.Ring()
				if got != owed {
					t.Fatalf("op %d: Ring() = %v, want %v (read %d, wakes %v, rung %v)", i, got, owed, read, wakes, rung)
				}
				if quietless := woken.Ring(); quietless != got {
					t.Fatalf("op %d: quiet deliveries changed Ring() from %v to %v", i, quietless, got)
				}
				rung = rung || got
			}
		}
	})
}
