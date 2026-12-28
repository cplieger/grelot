//go:build linux

package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/cplieger/go/httpwire"
)

const (
	// Longest is how long a call may take to be read, and how long to be answered. The one of a
	// watcher lasts 55 seconds.
	Longest = 2 * time.Minute
	// slowest is how many bytes a second a line carries at the least.
	slowest = 2 << 10
	// uploads is how many calls are read at once that need more than Longest for their size.
	uploads = 4
)

func timeFor(bytes int64) time.Duration { return time.Duration(bytes) * time.Second / slowest }

// patient gives a document the time that its size takes on a slow line, in a call and in an
// answer. Every other call keeps to Longest.
func (s *Server) patient(next http.Handler) http.Handler {
	room := make(chan struct{}, uploads)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := http.NewResponseController(w)
		if need := timeFor(r.ContentLength); need > Longest && carriesDocument(r) {
			if _, right := s.guard.machine(r.Header); !right {
				next.ServeHTTP(w, r) // it is refused before its body is read
				return
			}
			select {
			case room <- struct{}{}:
				defer func() { <-room }()
			default:
				s.api.Table().Catalog.WriteError(w, r, &httpwire.Error{Code: httpwire.CodeRateLimited, RetryAfter: time.Minute})
				return
			}
			s.extend(c.SetReadDeadline, need)
			s.extend(c.SetWriteDeadline, need+Longest)
		}
		next.ServeHTTP(&patientWriter{ResponseWriter: w, s: s, c: c}, r)
	})
}

// carriesDocument reports whether a call is one of those that take a document.
func carriesDocument(r *http.Request) bool {
	const items = prefix + pathItems
	return r.Method == http.MethodPost && r.URL.Path == items || r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, items+"/")
}

// extend lets the line of a call last for Longest and this much more.
func (s *Server) extend(until func(time.Time) error, more time.Duration) {
	if err := until(time.Now().Add(Longest + more)); err != nil {
		s.log.Warn("line.deadline.failed", "error_type", errorType(err))
	}
}

// patientWriter gives a large answer the time for its size.
type patientWriter struct {
	http.ResponseWriter
	s *Server
	c *http.ResponseController
}

func (w *patientWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *patientWriter) Write(b []byte) (int, error) {
	if need := timeFor(int64(len(b))); need > Longest {
		w.s.extend(w.c.SetWriteDeadline, need)
	}
	return w.ResponseWriter.Write(b)
}
