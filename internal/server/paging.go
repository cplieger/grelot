package server

import (
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/store"
)

// PageQuery is a List row's query with no filter of its own.
type PageQuery struct {
	httpwire.Page
}

// window is the store window a List row's call asks for.
func window(pos []byte, back bool, limit int) store.Window {
	return store.Window{After: pos, Back: back, Limit: limit}
}

// listOf answers rows as httpwire's page of p, sealing p's next and
// previous positions with the call's sealers.
func listOf[T, U any](next, prev func([]byte) (string, error), rows []T, p *store.Page[U]) (httpwire.List[T], error) {
	l := httpwire.List[T]{Items: rows, Offset: p.Offset, Total: p.Total}
	var err error
	if p.Next != nil {
		if l.NextCursor, err = next(p.Next); err != nil {
			return httpwire.List[T]{}, err
		}
	}
	if p.Prev != nil {
		if l.PrevCursor, err = prev(p.Prev); err != nil {
			return httpwire.List[T]{}, err
		}
	}
	return l, nil
}
