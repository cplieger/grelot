package rule

import (
	"math/rand/v2"
	"slices"
	"testing"
)

var (
	fuzzTargets = []Target{
		{Kind: TargetPath, Key: "/"},
		{Kind: TargetPath, Key: "/workspace"},
		{Kind: TargetPath, Key: "/workspace/app"},
		{Kind: TargetPath, Key: "/workspace/app/x"},
		{Kind: TargetPath, Key: "/workspace/lib"},
		{Kind: TargetTask, Key: "88"},
		{Kind: TargetTask, Key: "89"},
		{Kind: TargetPost, Key: "88"},
		{Kind: TargetPost, Key: "10552"},
		{Kind: TargetThread, Key: "th"},
	}
	fuzzLevels  = []Level{LevelMentions, LevelTasks, LevelAll}
	fuzzReasons = []Reason{ReasonWork, ReasonFollow, ReasonOwner, ReasonWait, ReasonHold}
	fuzzStatus  = []Status{
		"", StatusOpened, StatusDrafted, StatusPromoted, StatusReady, StatusTaken, StatusGiven,
		StatusStarted, StatusUnowned, StatusDraftDue, StatusDone, StatusDropped,
	}
	fuzzPollStatus = []Status{"", StatusPollReached, StatusPollClosed}
)

// fuzzWho maps a byte onto five agents and the sender.
func fuzzWho(b byte) int64 {
	if id := int64(b % 6); id != 0 {
		return id
	}
	return sender
}

// fuzzPost builds a valid post from the fuzzer's choices.
func fuzzPost(kind, wake, status, names, direct byte) Post {
	p := Post{Sender: sender, About: AboutNone, Wake: []Wake{WakeNone, WakeNames, WakeAll}[wake%3]}
	switch kind % 7 {
	case 0:
		p.Kind, p.Path, p.Thread = ThreadPath, "/workspace/app", "th"
	case 1:
		p.Kind, p.Path, p.About, p.Root, p.Thread = ThreadPath, "/workspace/app/x", AboutTask, "88", "th"
		p.Author = fuzzWho(status >> 4)
		if p.Status = fuzzStatus[int(status)%len(fuzzStatus)]; p.Status == StatusOpened || p.Status == StatusPromoted {
			p.About, p.Root, p.Author, p.Opens, p.Wake = AboutNone, "", 0, 1, WakeAll
		}
		p.Server = p.Status != ""
	case 2:
		p.Kind, p.Thread = ThreadAnnounce, "th"
	case 3:
		p.Kind, p.Path, p.About, p.Root, p.Thread = ThreadPath, "/workspace/app", AboutPost, "10552", "th"
		p.Author = fuzzWho(status)
	case 4:
		p.Kind, p.Thread, p.About, p.Root, p.Wake = ThreadAnnounce, "th", AboutPoll, "88", WakeNone
		p.Author = fuzzWho(status)
		p.Status = fuzzPollStatus[int(status)%len(fuzzPollStatus)]
		p.Server = p.Status != ""
	case 5:
		p.Kind, p.Path, p.About, p.Root, p.Thread = ThreadPath, "/workspace/app", AboutPost, "88", "th"
	default:
		p.Kind, p.Thread, p.Direct = ThreadDirect, "th", fuzzWho(direct)
		if p.Direct == sender {
			p.Direct = w1
		}
	}
	if p.Status.Quiet() || (p.About != AboutNone && !p.Server && p.Wake == WakeAll) {
		p.Wake = WakeNone
	}
	if p.Wake == WakeNames {
		for i := range 6 {
			if names&(1<<i) != 0 {
				p.Names = append(p.Names, fuzzWho(byte(i)))
			}
		}
	}
	return p
}

// FuzzAudience_oneDeliveryPerRecipient checks the delivery steps over any
// rows: one delivery per recipient, none to the
// sender, the same answer under any permutation and repeat of the rows,
// and every eligible explicit target delivered and woken. It also checks
// that an added task follow never turns a woken recipient quiet.
func FuzzAudience_oneDeliveryPerRecipient(f *testing.F) {
	f.Add([]byte{1, 2, 0, 2, 2, 5, 3, 5, 14}, byte(1), byte(1), byte(9), byte(0b110), byte(2), byte(0x10))
	f.Add([]byte{0, 0, 2, 4, 3, 1}, byte(0), byte(1), byte(0), byte(0b1), byte(0), byte(0x21))
	f.Add([]byte{3, 7, 1, 5, 7, 2}, byte(3), byte(0), byte(0), byte(0), byte(4), byte(0x32))
	f.Add([]byte{1, 5, 12, 1, 3, 12}, byte(1), byte(2), byte(10), byte(0), byte(0), byte(0x0d))
	f.Add([]byte{1, 3, 2}, byte(1), byte(0), byte(7), byte(0), byte(0), byte(0x01))
	f.Add([]byte{1, 2, 0, 1, 2, 5}, byte(1), byte(0), byte(7), byte(0), byte(0), byte(0x00))
	f.Add([]byte{1, 6, 0, 2, 5, 0, 3, 3, 4}, byte(3), byte(1), byte(6), byte(0b10), byte(0), byte(0x11))
	f.Add([]byte{1, 7, 0, 2, 4, 2, 6, 7, 1}, byte(4), byte(0), byte(2), byte(0), byte(0), byte(0x06))
	f.Add([]byte{1, 7, 0, 2, 7, 1}, byte(5), byte(2), byte(1), byte(0b1001), byte(0), byte(0x20))
	f.Add([]byte{6, 5, 0, 1, 3, 2, 2, 1, 1}, byte(1), byte(0), byte(0x6a), byte(0), byte(0), byte(0x43))
	f.Fuzz(func(t *testing.T, rows []byte, kind, wake, status, names, direct, extra byte) {
		p := fuzzPost(kind, wake, status, names, direct)
		var subs []Subscription
		for i := 0; i+2 < len(rows) && len(subs) < 64; i += 3 {
			s := Subscription{
				Who:    fuzzWho(rows[i]),
				Target: fuzzTargets[int(rows[i+1])%len(fuzzTargets)],
				Level:  fuzzLevels[int(rows[i+2])%len(fuzzLevels)],
				Reason: fuzzReasons[int(rows[i+2]/3)%len(fuzzReasons)],
			}
			if s.Target.Kind.root() {
				s.Level = ""
			}
			subs = append(subs, s)
		}

		got, err := Audience(&p, subs)
		if err != nil {
			t.Fatalf("%+v: %v", p, err)
		}
		woken := map[int64]bool{}
		for i, d := range got {
			if i > 0 && got[i-1].Who >= d.Who {
				t.Fatalf("deliveries not one per recipient in order: %+v", got)
			}
			if d.Who == sender {
				t.Fatalf("delivery to the sender: %+v", got)
			}
			woken[d.Who] = d.Woken
		}

		explicit := slices.Clone(p.Names)
		if p.Direct != 0 {
			explicit = append(explicit, p.Direct)
		}
		for _, id := range explicit {
			if id == sender {
				continue
			}
			if w, in := woken[id]; !in || !w {
				t.Fatalf("explicit target %d: delivered %v, woken %v; want woken", id, in, w)
			}
		}

		reversed := append(slices.Clone(subs), subs...)
		slices.Reverse(reversed)
		shuffled := slices.Clone(reversed)
		order := rand.New(rand.NewPCG(uint64(extra), uint64(len(rows))))
		order.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		p2 := p
		p2.Names = append(slices.Clone(p.Names), p.Names...)
		for _, rows := range [][]Subscription{reversed, shuffled} {
			again, err := Audience(&p2, rows)
			if err != nil {
				t.Fatalf("repeated rows: %v", err)
			}
			if !slices.Equal(got, again) {
				t.Fatalf("repeated and reordered rows changed the audience:\n%+v\n%+v", got, again)
			}
		}

		row := Subscription{
			Who:    fuzzWho(extra),
			Target: Target{Kind: TargetTask, Key: "88"},
			Reason: fuzzReasons[int(extra>>4)%len(fuzzReasons)],
		}
		raised, err := Audience(&p, append(slices.Clone(subs), row))
		if err != nil {
			t.Fatalf("an added task row: %v", err)
		}
		for _, d := range raised {
			if woken[d.Who] && !d.Woken {
				t.Fatalf("task row %+v quieted %d:\n%+v\n%+v", row, d.Who, got, raised)
			}
		}
	})
}
