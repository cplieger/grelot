package cli

import (
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/wire"
)

// "The advice goes by the kind and the state of the item": what a dropped part of a tree says is put right by taking it again, since
// it cannot be finished.
func TestTakeBack(t *testing.T) {
	for name, c := range map[string]struct {
		secret wire.Secret
		field  string
		want   string
	}{
		"why a part was dropped":            {wire.Secret{Of: wire.KindWork, State: wire.StateDropped}, "result", "`grelot take 7` brings it back"},
		"what came of a part":               {wire.Secret{Of: wire.KindWork, State: wire.StateDone}, "result", "`grelot done 7 '"},
		"why a document was dropped":        {wire.Secret{Of: wire.KindDocument, State: wire.StateDropped}, "why", "`grelot take 7` brings it back"},
		"why a question was dropped":        {wire.Secret{Of: wire.KindQuestion}, "why", "tell the user"},
		"the text of a dropped part":        {wire.Secret{Of: wire.KindWork, State: wire.StateDropped}, "text", "`grelot take 7` opens it again, and then `grelot change 7 --file="},
		"the title of a done part":          {wire.Secret{Of: wire.KindWork, State: wire.StateDone}, "title", "`grelot take 7` opens it again, and then `grelot change 7 --title="},
		"the title of a group that is done": {wire.Secret{Of: wire.KindWork, State: wire.StateDone, TakeBlocked: "all_finished"}, "title", "taking one of the tasks in it opens it again, and then `grelot change 7 --title="},
		"the title of an open part":         {wire.Secret{Of: wire.KindWork, State: "open"}, "title", "`grelot change 7 --title="},
	} {
		if got := (&run{}).takeBack(&c.secret, "7", c.field); !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
