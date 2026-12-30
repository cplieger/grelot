//go:build linux

package store

import (
	"context"
	"strings"

	"github.com/cplieger/go/textfold"
)

// folds keeps what a search of an item looks at: its title and its text without case and accents. Every save of new words calls it.
func (w work) folds(ctx context.Context, id int64, title, text string) error {
	return w.run(ctx, "update items set title_fold = ?2, text_fold = ?3 where id = ?1 and (title_fold is not ?2 or text_fold is not ?3)", id, folded(title), folded(text))
}

// folded is a text as [textfold.Fold] writes it, or nil where SQLite's lower() makes the same of it.
func folded(text string) any {
	f := textfold.Fold(text)
	if f == strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}, text) {
		return nil
	}
	return f
}
