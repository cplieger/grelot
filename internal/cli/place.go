package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cplieger/grelot/internal/canon"
	"github.com/cplieger/grelot/internal/where"
	"github.com/cplieger/grelot/internal/wire"
)

// noChange is the answer that keeps what one has said before.
const noChange = "no change"

// spot is what a word of a command stands for: a path as everybody names it, some agents, an
// item, or one of the words of its own.
type spot struct {
	path string
	word string // everyone, here or mine
	to   []string
	item int64
}

func (s *spot) String() string {
	switch {
	case s.item != 0:
		return digits(s.item)
	case len(s.to) > 0:
		return names(s.to)
	case s.word != "":
		return s.word
	}
	return s.path
}

// anyWord takes what is nothing else.
const anyWord = "<word>"

// spotOf reads a word that says where. words are those that can stand there beside a path,
// a number and agents.
func (r *run) spotOf(ctx context.Context, arg string, words ...string) (spot, error) {
	for _, w := range words {
		if arg == w {
			return spot{word: w}, nil
		}
	}
	if n := number(arg); n != 0 {
		r.asked.item = n
		return spot{item: n}, nil
	}
	if strings.HasPrefix(arg, "@") {
		var to list
		_ = to.Set(arg)
		for i := range to {
			to[i] = strings.TrimPrefix(to[i], "@")
		}
		r.asked.names, r.asked.name = to, to[0]
		return spot{to: to}, nil
	}
	res, err := r.paths(ctx)
	if err != nil {
		return spot{}, err
	}
	loc, err := res.Target(ctx, arg)
	if errors.Is(err, canon.ErrStray) && arg != "" && slices.Contains(words, anyWord) {
		return spot{word: arg}, nil
	}
	if errors.Is(err, canon.ErrStray) {
		return spot{}, usagef("%q is no place that grelot knows. Write a path whole, as %s/<repository>, an agent as '@<name>'%s, or the number of an item", arg, r.root(), orOne(words))
	}
	if err != nil {
		return spot{}, fmt.Errorf("grelot cannot name the path %s: %w", arg, err)
	}
	return spot{path: loc.Canonical}, nil
}

func orOne(words []string) string {
	if len(words) == 0 {
		return ""
	}
	return ", " + strings.Join(words, ", ")
}

// placement is a path where one works, with where its repository comes from.
type placement struct {
	wire.Place
	remote string
}

// placesOf names the paths where an agent works, each with the working copy it lies in.
func (r *run) placesOf(ctx context.Context, locals []string) (wire.Places, error) {
	res, err := r.paths(ctx)
	if err != nil {
		return nil, err
	}
	all := make(wire.Places, 0, len(locals))
	r.asked.paths = nil
	for _, local := range locals {
		loc, err := res.Path(ctx, local)
		if err != nil {
			return nil, fmt.Errorf("grelot cannot name the path %s: %w", local, err)
		}
		var p placement
		p.Path = wire.Path(loc.Canonical)
		if c := loc.Clone; c != nil && c.Repo != "" {
			p.Copy = wire.Mark(where.Checkout(ctx, c.GitDir, c.Toplevel))
			p.Repository, p.remote = wire.Address(where.Remote(c.Remote)), c.Remote
		}
		r.asked.paths = append(r.asked.paths, p)
		all = append(all, p.Place)
	}
	return all, nil
}

// copiesHere is the working copy that the command runs in, none outside of one.
func (r *run) copiesHere() []string {
	wd, err := r.Getwd()
	if err != nil {
		return nil
	}
	here, err := r.placesOf(context.Background(), []string{wd})
	if err != nil || here[0].Copy == "" {
		return nil
	}
	return []string{string(here[0].Copy)}
}
