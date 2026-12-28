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
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// trickle is a body on a slow line: an eighth of it at a time.
type trickle struct {
	rest  []byte
	piece int
}

func (b *trickle) Read(p []byte) (int, error) {
	if len(b.rest) == 0 {
		return 0, io.EOF
	}
	time.Sleep(time.Millisecond * time.Duration(min(len(p), b.piece)) * 400 / time.Duration(b.piece)) // the line
	n := copy(p, b.rest[:min(len(b.rest), b.piece)])
	b.rest = b.rest[n:]
	return n, nil
}

// "For the calls that carry a document the time to read grows with its size; all other calls keep
// their two minutes, and at most a few such uploads run at once." The two minutes are two seconds here.
func TestPatient(t *testing.T) {
	l := newLab(t)
	defer l.end()
	l.register("ann")
	line := httptest.NewUnstartedServer(l.Handler())
	line.Config.ReadTimeout, line.Config.WriteTimeout = 2*time.Second, 2*time.Second
	line.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		if tcp, ok := c.(*net.TCPConn); ok { // or the whole answer waits in the kernel, and the server has long finished
			if err := tcp.SetWriteBuffer(64 << 10); err != nil {
				t.Error(err)
			}
		}
		return ctx
	}
	line.Start()
	defer line.Close()
	call := func(ctx context.Context, method, path string, body any, sent func([]byte) io.Reader) *http.Request {
		t.Helper()
		var in io.Reader
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			in = sent(b)
		}
		r, err := http.NewRequestWithContext(ctx, method, line.URL+path, in)
		if err != nil {
			t.Fatal(err)
		}
		if r.Header = l.request("ann", method, path, body).Header; body != nil {
			r.ContentLength = int64(len(b))
		}
		return r
	}
	slowly := func(b []byte) io.Reader { return &trickle{b, len(b)/8 + 1} }
	text := wire.Text(strings.Repeat("a plan. ", 300<<10/8))
	document := wire.NewItem{Path: "/workspace/x", Title: "a plan", Text: text, Document: true}

	resp, err := line.Client().Do(call(t.Context(), "POST", "/api/items", document, slowly))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("a document on a slow line: %v %v", resp, err)
	}
	resp.Body.Close()
	short := wire.NewItem{Path: "/workspace/x", Title: "a message", Text: text[:1<<10]}
	if resp, err := line.Client().Do(call(t.Context(), "POST", "/api/items", short, slowly)); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusCreated {
			t.Error("a message has more than its two minutes too")
		}
	}

	t.Run("read slowly", func(t *testing.T) {
		large := document
		large.Text = wire.Text(strings.Repeat("a plan. ", 2<<20/8))
		id := say[wire.Posted](l, "ann", "POST", "/api/items", large).Item.ID
		narrow := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if tcp, ok := c.(*net.TCPConn); ok {
				err = tcp.SetReadBuffer(64 << 10)
			}
			return c, err
		}}}
		defer narrow.CloseIdleConnections()
		resp, err := narrow.Do(call(t.Context(), "GET", fmt.Sprintf("/api/items/%d", id), nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		time.Sleep(3 * time.Second) // the line
		var got wire.Shown
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || got.Item.Text != string(large.Text) {
			t.Errorf("%d bytes of the document arrive: %v", len(got.Item.Text), err)
		}
	})

	t.Run("a few at once", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		began, done := make(chan struct{}), make(chan struct{}, uploads)
		var bodies []*io.PipeWriter
		for range uploads {
			held, more := io.Pipe()
			bodies = append(bodies, more)
			go func() {
				if resp, err := line.Client().Do(call(ctx, "POST", "/api/items", document, func([]byte) io.Reader { return held })); err == nil {
					resp.Body.Close()
				}
				done <- struct{}{}
			}()
			go func() {
				_, _ = more.Write([]byte("{")) // it has arrived when somebody reads it
				began <- struct{}{}
			}()
		}
		for range uploads {
			<-began
		}
		fast := func(b []byte) io.Reader { return bytes.NewReader(b) }
		var code int
		for range 100 { // the four have to reach the server first
			resp, err := line.Client().Do(call(t.Context(), "POST", "/api/items", document, fast))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if code = resp.StatusCode; code == http.StatusTooManyRequests {
				if resp.Header.Get("Retry-After") != "60" {
					t.Errorf("it says to come back in %q", resp.Header.Get("Retry-After"))
				}
				break
			}
		}
		if code != http.StatusTooManyRequests {
			t.Errorf("one more than %d is answered %d", uploads, code)
		}
		wrong := call(t.Context(), "POST", "/api/items", document, fast)
		wrong.Header.Set("Authorization", "Bearer no-key-at-all")
		if resp, err := line.Client().Do(wrong); err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("without the key it is answered %d", resp.StatusCode)
			}
		}
		if resp, err := line.Client().Do(call(t.Context(), "POST", "/api/items", short, fast)); err != nil || resp.StatusCode != http.StatusCreated {
			t.Errorf("a message beside them: %v %v", resp, err)
		} else {
			resp.Body.Close()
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
