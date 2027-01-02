//go:build linux

package webhooks_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/webhook"
	"github.com/cplieger/grelot/providers/webhooks"
)

// "marotte's notify route: POST /api/sessions/<session>/notify", with the line as text, the sender as source and the same key for a
// repeat, as its configuration page has it.
func TestMarotte(t *testing.T) {
	all, broken := webhook.Load(t.Context(), "", webhook.WithShipped(), webhook.WithTemplates(webhooks.FS))
	if len(broken) > 0 || len(all.All()) != 1 {
		t.Fatalf("%d files, broken are %+v", len(all.All()), broken)
	}
	m, _ := all.Get("marotte")
	values := func(session string) webhook.Values {
		return webhook.Values{"address": masked.NewSecret("http://marotte.example:9847"), "key": masked.NewSecret("sentinel-key"), "session": masked.NewSecret(session)}
	}
	p, err := m.Preview(values("a1-b2"), webhook.Message{Text: "[grelot:a-1] a line", App: "grelot", ID: "a-1"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Method != http.MethodPost || p.Host != "marotte.example:9847" || len(p.Headers) != 1 || p.Headers[0].Name != "Authorization" || strings.Contains(p.Headers[0].Value, "sentinel") {
		t.Errorf("it sends %+v", p)
	}
	for _, want := range []string{`"text":"[grelot:a-1] a line"`, `"source":"grelot"`, `"dedupe_key":"a-1"`} {
		if !strings.Contains(strings.ReplaceAll(p.Body, `": "`, `":"`), want) {
			t.Errorf("its body has no %s: %s", want, p.Body)
		}
	}
	for _, session := range []string{"..", ".", "", "a\nb", "{{nothing}}"} { // a session is what an agent says it is
		if m.Check(values(session), webhook.Reach{Home: true}) == nil {
			t.Errorf("the session %q is taken into the address", session)
		}
	}
}
