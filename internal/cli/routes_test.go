package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync"
	"testing"
)

// routeAnswer is what a routeServer answers one route with.
type routeAnswer struct {
	body   string
	status int
}

// seen is one request a routeServer took.
type seen struct {
	header http.Header
	method string
	path   string
	query  string
	body   string
}

// routeServer answers each "METHOD /path" it was given and 404 otherwise,
// keeping every request it took.
type routeServer struct {
	answers map[string]routeAnswer
	URL     string
	got     []seen
	mu      sync.Mutex
}

func newRouteServer(t *testing.T, answers map[string]routeAnswer) *routeServer {
	t.Helper()
	rs := &routeServer{answers: answers}
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rs.mu.Lock()
		rs.got = append(rs.got, seen{header: r.Header.Clone(), method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, body: string(body)})
		a, ok := rs.answers[r.Method+" "+r.URL.Path]
		rs.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, envelope("not_found", "no route "+r.Method+" "+r.URL.Path))
			return
		}
		if a.status == 0 {
			a.status = http.StatusOK
		}
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
	}))
	t.Cleanup(srv.Close)
	rs.URL = srv.URL
	return rs
}

// requests answers the requests taken so far.
func (rs *routeServer) requests() []seen {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return append([]seen(nil), rs.got...)
}

// sent answers the requests to "METHOD /path".
func (rs *routeServer) sent(route string) []seen {
	var out []seen
	for _, s := range rs.requests() {
		if s.method+" "+s.path == route {
			out = append(out, s)
		}
	}
	return out
}

// bodyOf decodes the JSON body s carried.
func bodyOf(t *testing.T, s seen) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s.body), &m); err != nil {
		t.Fatalf("body %q: %v", s.body, err)
	}
	return m
}

// refusalWith is httpwire's envelope of code, message and remediation,
// with fields as raw JSON, "" for none.
func refusalWith(code, message, remediation, fields string) string {
	b, err := json.Marshal(map[string]any{"code": code, "message": message, "remediation": remediation, "request_id": "r1"})
	if err != nil {
		panic(err)
	}
	if fields == "" {
		return string(b)
	}
	return string(b[:len(b)-1]) + `,"fields":` + fields + `}`
}

// messageRow is a history or inbox row: post id from @beta in a direct
// thread, its subject and body text.
func messageRow(id int, text string) string {
	return `{"at":"2026-11-05T09:00:00Z","wake":"none","about":{"kind":"none"},"thread":{"kind":"direct","id":3,"direct":{"id":2,"name":"ada","registered":true}},` +
		`"ref":{"kind":"post","id":` + strconv.Itoa(id) + `},"sender":{"id":3,"name":"beta","registered":true},"subject":"s","body":"` + text + `"}`
}
