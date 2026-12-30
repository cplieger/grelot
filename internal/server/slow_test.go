//go:build linux

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// trickle is a body on a slow line: an eighth of it at a time, and all of it in more than [Longest].
type trickle struct {
	rest  []byte
	piece int
}

func (b *trickle) Read(p []byte) (int, error) {
	if len(b.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.rest[:min(len(b.rest), b.piece)])
	time.Sleep(Longest / 5 * time.Duration(n) / time.Duration(b.piece)) // the line
	b.rest = b.rest[n:]
	return n, nil
}

func slowly(b []byte) io.Reader { return &trickle{b, len(b)/8 + 1} }
func fast(b []byte) io.Reader   { return bytes.NewReader(b) }

// line is a server at the end of a line on which nothing waits: what one side writes the other has to read first.
type line struct {
	*lab
	http.Client
	calls chan net.Conn
	over  chan struct{}
}

func (l *line) Accept() (net.Conn, error) {
	select {
	case c := <-l.calls:
		return c, nil
	case <-l.over:
		return nil, net.ErrClosed
	}
}
func (*line) Close() error   { return nil }
func (*line) Addr() net.Addr { return &net.TCPAddr{} }

// onLine runs a test against such a server, with the times that grelotd gives it.
func onLine(t *testing.T, name string, test func(*line)) {
	t.Helper()
	minutes(t, name, func(lab *lab) {
		l := &line{lab: lab, calls: make(chan net.Conn), over: make(chan struct{})}
		l.Transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			mine, its := net.Pipe()
			l.calls <- its
			return mine, nil
		}}
		s := &http.Server{Handler: lab.Handler(), ReadTimeout: Longest, WriteTimeout: Longest}
		served := make(chan error, 1)
		go func() { served <- s.Serve(l) }()
		test(l)
		l.CloseIdleConnections()
		close(l.over)
		if err := s.Close(); err != nil {
			l.t.Error(err)
		}
		<-served
		time.Sleep(Longest) // the client reads on in the body of a call that was given up, for as long as one piece of it takes
	})
}

func (l *line) call(ctx context.Context, method, path string, body any, sent func([]byte) io.Reader) *http.Request {
	l.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		l.t.Fatal(err)
	}
	var in io.Reader
	if body != nil {
		in = sent(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, "http://grelot"+path, in)
	if err != nil {
		l.t.Fatal(err)
	}
	if r.Header = l.request("ann", method, path, body).Header; body != nil {
		r.ContentLength = int64(len(b))
	}
	return r
}

// answered is the code of a call that has an answer, and 0 for one without.
func (l *line) answered(r *http.Request) (code int, h http.Header) {
	l.t.Helper()
	resp, err := l.Do(r)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		l.t.Error(err)
	}
	return resp.StatusCode, resp.Header
}

// "For the calls that carry a document the time to read grows with its size; all other calls keep
// their two minutes, and at most a few such uploads run at once."
func TestPatient(t *testing.T) {
	text := wire.Text(strings.Repeat("a plan. ", 300<<10/8))
	document := wire.NewItem{Path: "/workspace/x", Title: "a plan", Text: text, Document: true}
	short := wire.NewItem{Path: "/workspace/x", Title: "a message", Text: text[:1<<10]}
	onLine(t, "written slowly", func(l *line) {
		began := time.Now()
		if code, _ := l.answered(l.call(l.t.Context(), "POST", "/api/items", document, slowly)); code != http.StatusCreated || time.Since(began) < Longest {
			l.t.Errorf("a document on a slow line is answered %d after %v", code, time.Since(began))
		}
		if code, _ := l.answered(l.call(l.t.Context(), "POST", "/api/items", short, slowly)); code == http.StatusCreated {
			l.t.Error("a message has more than its two minutes too")
		}
	})
	onLine(t, "read slowly", func(l *line) {
		large := document
		large.Text = wire.Text(strings.Repeat("a plan. ", 2<<20/8))
		id := say[wire.Posted](l.lab, "ann", "POST", "/api/items", large).Item.ID
		resp, err := l.Do(l.call(l.t.Context(), "GET", fmt.Sprintf("/api/items/%d", id), nil, nil))
		if err != nil {
			l.t.Fatal(err)
		}
		defer resp.Body.Close()
		time.Sleep(Longest + time.Minute) // the line
		var got wire.Shown
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || got.Item.Text != string(large.Text) {
			l.t.Errorf("%d bytes of the document arrive: %v", len(got.Item.Text), err)
		}
	})
	onLine(t, "a few at once", func(l *line) {
		ctx, stop := context.WithCancel(l.t.Context())
		defer stop()
		done := make(chan struct{}, uploads)
		var bodies []*io.PipeWriter
		for range uploads {
			held, more := io.Pipe()
			bodies = append(bodies, more)
			go func() {
				if resp, err := l.Do(l.call(ctx, "POST", "/api/items", document, func([]byte) io.Reader { return held })); err == nil {
					resp.Body.Close()
				}
				done <- struct{}{}
			}()
		}
		synctest.Wait() // all of them have reached the server, and wait for the rest of their bodies
		if code, h := l.answered(l.call(l.t.Context(), "POST", "/api/items", document, fast)); code != http.StatusTooManyRequests || h.Get("Retry-After") != "60" {
			l.t.Errorf("one more than %d is answered %d, to come back in %q", uploads, code, h.Get("Retry-After"))
		}
		wrong := l.call(l.t.Context(), "POST", "/api/items", document, fast)
		wrong.Header.Set("Authorization", "Bearer no-key-at-all")
		if code, _ := l.answered(wrong); code != http.StatusUnauthorized {
			l.t.Errorf("without the key it is answered %d", code)
		}
		if code, _ := l.answered(l.call(l.t.Context(), "POST", "/api/items", short, fast)); code != http.StatusCreated {
			l.t.Errorf("a message beside them is answered %d", code)
		}
		stop()
		for _, more := range bodies { // the client waits for the body of a call that it has given up
			more.Close()
		}
		for range uploads {
			<-done
		}
	})
}
