//go:build linux

package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/cplieger/access"
	"github.com/cplieger/go/httpwire"
)

const (
	// usual is how long a port reads a call. Its answer has twice that.
	usual = 30 * time.Second
	// slowest is how many bytes a second a line carries at the least.
	slowest = 2 << 10
	// uploads is how many calls are read at once that need more than longest for their size.
	uploads = 4
	longest = 2 * time.Minute
)

func timeFor(bytes int64) time.Duration { return time.Duration(bytes) * time.Second / slowest }

// patient gives a document the time that its size takes on a slow line, in a call and in an
// answer. Every other call keeps to the times of the port.
func (s *Server) patient(next http.Handler) http.Handler {
	room := make(chan struct{}, uploads)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := http.NewResponseController(w)
		if need := timeFor(r.ContentLength); need > usual && carriesDocument(r) {
			if need > longest {
				select {
				case room <- struct{}{}:
					defer func() { <-room }()
				default:
					if _, err := s.people.Authenticator().Authenticate(r.WithContext(access.Passive(r.Context()))); err != nil {
						next.ServeHTTP(w, r) // it is refused before its body is read, in the right words
						return
					}
					s.api.Table().Catalog.WriteError(w, r, &httpwire.Error{Code: httpwire.CodeRateLimited, RetryAfter: time.Minute})
					return
				}
			}
			s.extend(c.SetReadDeadline, need)
			s.extend(c.SetWriteDeadline, need+longest)
		}
		next.ServeHTTP(&patientWriter{ResponseWriter: w, s: s, c: c}, r)
	})
}

// carriesDocument reports whether a call is one of those that take a document.
func carriesDocument(r *http.Request) bool {
	const items = prefix + pathItems
	return r.Method == http.MethodPost && r.URL.Path == items || r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, items+"/")
}

// extend lets the line of a call last for longest and this much more.
func (s *Server) extend(until func(time.Time) error, more time.Duration) {
	if err := until(time.Now().Add(longest + more)); err != nil {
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
	if need := timeFor(int64(len(b))); need > usual {
		w.s.extend(w.c.SetWriteDeadline, need)
	}
	return w.ResponseWriter.Write(b)
}
