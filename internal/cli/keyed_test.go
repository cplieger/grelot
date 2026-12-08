package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// dropFirstServer drops, unanswered, the first send of each keyed write,
// keyed by its Idempotency-Key, and answers the resend with answer; it
// counts the sends of each key.
type dropFirstServer struct {
	sends map[string]int
	URL   string
	mu    sync.Mutex
}

func newDropFirstServer(t *testing.T, answer string) *dropFirstServer {
	t.Helper()
	d := &dropFirstServer{sends: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		d.mu.Lock()
		d.sends[key]++
		first := d.sends[key] == 1
		d.mu.Unlock()
		if key != "" && first {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	d.URL = srv.URL
	return d
}

func (d *dropFirstServer) keyedSends() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string]int{}
	for k, n := range d.sends {
		if k != "" {
			out[k] = n
		}
	}
	return out
}

// Each keyed command survives a dropped first send: the client resends
// it once under its one key and prints the answer once.
func TestKeyedCommands_aDroppedSendIsResentUnderOneKey(t *testing.T) {
	const posted = `{"message":7,"thread":3,"recipients":{"total":1,"same_environment":1,"other":0,"woken":[]},"notices":[]}`
	const reservation = `{"reservation":{"id":5,"path":"/workspace/a","ttl":"30m","expires_at":"2030-01-01T00:00:00Z"}}`
	for _, c := range []struct {
		answer string
		want   string
		name   string
		args   []string
	}{
		{name: "post", answer: posted, want: "grelot: message 7 posted to @bob (thread 3)", args: []string{"post", "@bob", "hello", "--name", "no change", "--paths", "no change", "--desc", "no change"}},
		{name: "reserve", answer: reservation, want: "grelot: reservation 5 held on /workspace/a", args: []string{"reserve", "/workspace/a", "--ttl=30m", "--reason", "editing"}},
		{name: "renew", answer: reservation, want: "grelot: reservation 5 on /workspace/a renewed for 30m", args: []string{"renew", "5", "--ttl=30m"}},
		{name: "release", answer: reservation, want: "grelot: reservation 5 on /workspace/a released", args: []string{"release", "5"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDropFirstServer(t, c.answer)
			a := newAgent(t, &testServer{URL: d.URL}, "s-1", "")
			a.env.Stdin = strings.NewReader("the body")
			code, out, errOut := a.run(c.args...)
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			if n := strings.Count(out, c.want); n != 1 {
				t.Errorf("stdout carries %q %d times, want once: %q", c.want, n, out)
			}
			sends := d.keyedSends()
			if len(sends) != 1 {
				t.Fatalf("keys sent %v, want one key", sends)
			}
			for key, n := range sends {
				if n != 2 {
					t.Errorf("key %s sent %d times, want 2: the drop and one resend", key, n)
				}
			}
		})
	}
}

// A keyed command whose sends both go unanswered says it may have run and
// names the command that reads its result.
func TestKeyedCommands_noAnswerSaysTheOutcomeIsUnknown(t *testing.T) {
	a := newAgent(t, &testServer{URL: unreachableAfterHeaders(t)}, "s-1", "")
	a.env.Stdin = strings.NewReader("the body")
	code, out, errOut := a.run("post", "@bob", "hello", "--name", "no change", "--paths", "no change", "--desc", "no change")
	if code != exitFailed {
		t.Errorf("exit %d, want %d", code, exitFailed)
	}
	if strings.Contains(out, "posted") {
		t.Errorf("stdout %q reports a post", out)
	}
	want := "grelot: the server did not answer, so the outcome is unknown: check grelot history --from '@me' before you try again"
	if !strings.Contains(errOut, want) {
		t.Errorf("stderr %q, want %q", errOut, want)
	}
}

// unreachableAfterHeaders is a server that reads every request and closes
// its connection unanswered.
func unreachableAfterHeaders(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
