package cli

import (
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/wire"
)

// asking are the options of post and change that make a question of an item.
func asking(fs *flag.FlagSet) *wire.Asking {
	a := &wire.Asking{}
	fs.Func("ask", "", func(v string) error {
		var who list
		_ = who.Set(v)
		for _, name := range who {
			a.Ask = append(a.Ask, wire.Name(strings.TrimPrefix(name, "@")))
		}
		return nil
	})
	fs.Func("choices", "", func(v string) error {
		var all list
		_ = all.Set(v)
		for _, c := range all {
			a.Choices = append(a.Choices, wire.Choice(c))
		}
		return nil
	})
	fs.IntVar((*int)(&a.Rows), "rows", 0, "")
	fs.Func("closes", "", func(v string) error { return closes(a, v) })
	return a
}

// closes reads --closes: a length of time, a number of answers, or both with a comma between them.
func closes(a *wire.Asking, v string) error {
	for part := range strings.SplitSeq(v, ",") {
		part = strings.TrimSpace(part)
		if number(part) != 0 {
			n, err := strconv.Atoi(part)
			if err != nil {
				return err
			}
			a.ClosesAfter = wire.Enough(n)
			continue
		}
		var after span
		if err := after.Set(part); err != nil {
			return fmt.Errorf("%w, or with a number of answers behind it: --closes='4h,5'", err)
		}
		a.ClosesMS = wire.KeepMS(time.Duration(after).Milliseconds())
	}
	return nil
}

// asks says of a question in a line whom it asks and how far that is.
func asks(i *wire.Item) string {
	q := i.Question
	if q == nil {
		return ""
	}
	who, answered := make([]string, len(q.Asked)), 0
	for k, a := range q.Asked {
		if who[k] = a.Name; a.AnsweredAt != nil {
			answered++
		}
	}
	what := "a question"
	if q.Choices != nil {
		what = "a vote"
	}
	text := " · " + what + " to " + someNames(who)
	if len(who) > 1 {
		text += fmt.Sprintf(", %d of %d have answered", answered, len(who))
	}
	switch {
	case i.TakenBack:
	case q.ClosedAt != nil && i.FinishedBy != "":
		text += ", closed by @" + i.FinishedBy + ", " + at(q.ClosedAt)
	case q.ClosedAt != nil:
		text += ", closed " + at(q.ClosedAt)
	case q.ClosesAt != nil:
		text += ", open until " + at(q.ClosesAt)
	default:
		text += ", open"
	}
	return text
}

// question shows what was answered: in a vote how many chose what and who, row by row, and who has not answered. me is
// told how, where the question waits for it.
func (r *run) question(i *wire.Item) {
	q := i.Question
	if q == nil {
		return
	}
	var said, silent, again []string
	for _, a := range q.Asked {
		switch {
		case a.AnsweredAt == nil:
			silent = append(silent, "@"+a.Name)
		case a.Waits:
			again = append(again, "@"+a.Name)
			fallthrough
		default:
			said = append(said, "@"+a.Name+" ("+stamp(*a.AnsweredAt)+")")
		}
	}
	r.votes(q)
	r.sayAll("  Answered by %s.", said)
	if q.ClosedAt != nil {
		r.sayAll("  Not answered by %s.", silent)
		return
	}
	r.sayAll("  Not yet answered by %s.", silent)
	r.sayAll("  Something was said since: it waits for %s again.", again)
	if slices.Contains(silent, "@"+r.self) {
		r.out.say("  It waits for your answer: %s", r.howToAnswer(i))
	}
}

// votes shows how many chose what, and who, a line for each row.
func (r *run) votes(q *wire.Question) {
	for row := range int(q.Rows) {
		known := "  Chosen"
		if q.Rows > 1 {
			known = fmt.Sprintf("  Row %d", row+1)
		}
		words := make([]string, len(q.Choices))
		for k, c := range q.Choices {
			who := choosing(q, row, c)
			if words[k] = fmt.Sprintf("%s: %d", c, len(who)); len(who) > 0 {
				words[k] += " (" + names(who) + ")"
			}
		}
		r.out.say("%s", theirs(known, words...))
	}
}

// choosing are those who have chosen this in a row.
func choosing(q *wire.Question, row int, choice string) (who []string) {
	for _, a := range q.Asked {
		if row < len(a.Chosen) && a.Chosen[row] == choice {
			who = append(who, a.Name)
		}
	}
	return who
}

// howToAnswer is the command for that, with the first choices as an example.
func (r *run) howToAnswer(i *wire.Item) string {
	id, q := digits(int64(i.ID)), i.Question
	if len(q.Choices) == 0 {
		return r.toRun("", cmdReply, id) + ", with the text on stdin"
	}
	choice, rest := q.Choices[0], ""
	if q.Rows > 1 {
		choice, rest = fmt.Sprintf("1 %s, 2 %s", q.Choices[0], q.Choices[1]), ", or one choice for all rows"
	}
	return r.toRun("grelot reply "+id+" --choice=<one of them>", cmdReply, id, opt("choice", choice)) + rest
}

// questionSays says of a question that is new or changed when it is over.
func questionSays(i *wire.Item) string {
	switch q := i.Question; {
	case q == nil:
		return ""
	case q.ClosesAt == nil:
		return " It is a question, and stays until it is answered."
	default:
		return fmt.Sprintf(" It is a question, open until %s. You are woken when all have answered: `grelot show %d` says who has.", stamp(*q.ClosesAt), i.ID)
	}
}

func someNames(all []string) string {
	if more := len(all) - 5; more > 0 { // it can be a hundred
		return names(all[:5]) + " and " + count(more, "other")
	}
	return names(all)
}

func (r *run) noMessage(no *client.RefusedError) string {
	if len(r.asked.asks) > 0 {
		return r.say("only a message becomes a question, and who is asked in one stays the same. Post a new one", no)
	}
	return r.say("{item} is work, a document or a question, and stays that. Only a message becomes something else", no)
}

func (r *run) noChoice(no *client.RefusedError) string {
	text := "there is no such choice in " + digits(r.asked.item)
	if len(no.Facts.Choices) > 1 {
		text += ". There are: " + strings.Join(each(no.Facts.Choices, strconv.Quote), ", ")
	}
	if no.Facts.Rows > 1 {
		text += fmt.Sprintf(". It has %d rows: give one choice for all of them, or each row once as in '1 %s, 2 %s'", no.Facts.Rows, no.Facts.Choices[0], no.Facts.Choices[1])
	}
	return text
}

// askedIn is the name of who is asked that a refusal is about, "" when it is about something else.
func (r *run) askedIn(no *client.RefusedError) string {
	if i, ok := indexIn(no.Fields, "ask"); ok && i < len(r.asked.asks) {
		return string(r.asked.asks[i])
	}
	return ""
}
