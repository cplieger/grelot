package rule

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// All stands for all who follow a place or work there, where somebody says who is asked.
const All = "all"

// Asked is what a question hangs on: how many were asked and have answered, and when it closes.
type Asked struct {
	Closes  time.Time // zero while nothing says so
	Last    time.Time // the newest answer
	Enough  int       // the one who asked wants to hear when so many have answered, 0 for not
	All     int
	Answers int
}

// News is why the one who asked agents hears of an answer that is counted now, when there were fewer before.
// It is empty while they wait on.
func (a Asked) News(before int) Why {
	switch {
	case a.Answers <= before:
	case a.Answers == a.All:
		return AllAnswered
	case a.Answers == a.Enough:
		return EnoughAnswered
	}
	return ""
}

// Late says of a question that is over whether the one who asked has heard of it in the same moment: its last answer came
// just before that, or the one that they wanted to wait for.
func (a Asked) Late() bool {
	return (a.Answers == a.All || a.Answers == a.Enough) && a.Closes.Sub(a.Last) < SameMoment
}

// Choose reads what somebody chooses in a vote: one choice for all its rows, or as "1 yes, 2 no" one for each row that
// they name. It gives the choice for each row, empty for those that are not named. It is false for a choice or a row that
// the vote does not have, and for a row that is named twice.
func Choose(said string, choices []string, rows int) (chosen []string, ok bool) {
	chosen = make([]string, rows)
	if said = strings.TrimSpace(said); slices.Contains(choices, said) {
		for i := range chosen {
			chosen[i] = said
		}
		return chosen, true
	}
	for part := range strings.SplitSeq(said, ",") {
		row, choice, _ := strings.Cut(strings.TrimSpace(part), " ")
		n, err := strconv.Atoi(row)
		choice = strings.TrimSpace(choice)
		if err != nil || n < 1 || n > rows || chosen[n-1] != "" || !slices.Contains(choices, choice) {
			return nil, false
		}
		chosen[n-1] = choice
	}
	return chosen, true
}

// Close says whether by can end the question, or say what came of it: the one who asked, and the user.
func (i Item) Close(by Who) No {
	switch {
	case i.TakenBack:
		return WasTakenBack
	case by.Is(i.Author), by.Agent == User:
		return ""
	}
	return NotYours
}
