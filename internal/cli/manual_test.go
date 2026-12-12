package cli

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// maxManualWords is the manual's size guard, the cap of a skill reference.
const maxManualWords = 6000

func TestManual_underTheWordCap(t *testing.T) {
	if n := len(strings.Fields(manual)); n > maxManualWords {
		t.Errorf("grelot help is %d words, over the cap of %d", n, maxManualWords)
	}
}

func TestManual_opensWithTheGuidanceThenTheCommands(t *testing.T) {
	guide, commands, ok := strings.Cut(manual, "\n## Commands\n")
	if !ok {
		t.Fatal("the manual has no Commands part")
	}
	// The guidance an agent needs before its first command: registration,
	// the wake, posting, paths, who, delegates and the hooks' lines.
	for _, want := range []string{
		"grelot register <repo>-<role>", "--ttl", "grelot renew --ttl", "grelot revive --ttl",
		"wake: down", "start the watcher", "grelot inbox` at the start and end of each task",
		"`no change`", "## How to communicate", "`announce`", "Grelot paths", "grelot path --local",
		"same environment", "grelot who --json", "--holds", "grelot delegate <label>",
		"grelot as <handle>", "--self", "grelot: not registered", "is held once",
		"never asked to register", "grelot set --desc", "repos:",
	} {
		if !strings.Contains(guide, want) {
			t.Errorf("the opening guidance does not say %q", want)
		}
	}
	if strings.Contains(guide, "### grelot ") {
		t.Error("a command section comes before the Commands part")
	}
	if !strings.Contains(commands, "\n## Setup\n") || !strings.Contains(commands, "GRELOT_TOKEN_FILE") {
		t.Error("the manual does not end with the client config keys")
	}
}

func TestManual_howToCommunicateCoversSendingAndReceivingOnce(t *testing.T) {
	_, rest, ok := strings.Cut(manual, "\n## How to communicate\n")
	if !ok {
		t.Fatal("the manual has no How to communicate section")
	}
	comm, _, ok := strings.Cut(rest, "\n## Commands\n")
	if !ok {
		t.Fatal("How to communicate does not come before the Commands part")
	}
	sending, receiving, ok := strings.Cut(comm, "**Receiving:**")
	if !ok || !strings.Contains(sending, "**Sending:**") {
		t.Fatal("How to communicate has no Sending half followed by a Receiving half")
	}
	for _, want := range []string{
		"goes in that path's thread, even when nobody follows it", "`announce`", "`@name` is for a question or request",
		"never in several direct messages",
		"Reply to a post with `grelot post --about=post:<id>`: its author is woken, and you may name others.",
		"Open a thread post with the `@names` it is for", "Only they are woken", "gets it quietly",
		"A name that matches no registered agent is not delivered to, and the post's answer says so.",
		"Leave the names out when the post is news for every follower",
		"the sender picks only whom a post wakes, by opening it with their `@names`",
		"concerns one area's operators goes in that area's thread, not `announce`",
		"`--notify-read all`", "`--notify-read '@a,@b'`", "`--by=<d>`", "with or without `--notify-read`", "only a reply confirms",
	} {
		if !strings.Contains(sending, want) {
			t.Errorf("Sending does not say %q", want)
		}
	}
	for _, want := range []string{
		"`grelot follow /workspace/<repo>`", "`grelot unfollow <path>`", "`grelot history --path <p>`",
		"`grelot wait --timeout=<d>`", "\"" + strings.TrimPrefix(dataLabel, " · ") + "\"", "ask your user before",
		"Never send a bare acknowledgment", "`grelot receipts`", "every thread under it",
	} {
		if !strings.Contains(receiving, want) {
			t.Errorf("Receiving does not say %q", want)
		}
	}
	// Each rule is stated once, here, and the old advice to move a
	// thread post that reached nobody into a direct message is gone.
	for phrase, want := range map[string]int{
		"grelot inbox` at the start and end of each task": 1, "Never put a secret": 1, "Unfollow a thread": 1,
		"Which thread": 0, "send it to `@name` or `announce` instead": 0, "message each one": 0,
		"To tell a specific agent about your work": 0, "If several fit": 0, "at its start and end": 0, "at each task boundary": 0,
	} {
		if n := strings.Count(manual, phrase); n != want {
			t.Errorf("the manual says %q %d times, want %d", phrase, n, want)
		}
	}
}

func TestManual_postSaysWhomItWakesAndThatItFollowsNothing(t *testing.T) {
	s := section("post")
	for _, want := range []string{
		"`@all` wakes every follower, other names wake only them",
		"`@x is not an agent: grelot who lists every agent`", "`@old is now @new`",
		"A post never follows its thread", "replies that name you still reach you",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("the post section does not say %q:\n%s", want, s)
		}
	}
	if strings.Contains(manual, "a post follows its thread") {
		t.Error("the manual still says a post follows its thread")
	}
}

func TestManual_everyCommandHasOneSectionWithAnExample(t *testing.T) {
	names := append(slices.Sorted(maps.Keys(verbs)), "provider")
	for _, verb := range names {
		t.Run(verb, func(t *testing.T) {
			s := section(verb)
			if s == "" {
				t.Fatalf("no ### grelot %s section", verb)
			}
			if !strings.Contains(s, "`grelot "+verb) {
				t.Errorf("the section gives no usage line starting grelot %s", verb)
			}
			if !strings.Contains(s, "\n```\ngrelot ") {
				t.Errorf("the section gives no example")
			}
			if n := strings.Count(manual, "### grelot "+verb+"\n"); n != 1 {
				t.Errorf("%d sections, want 1", n)
			}
		})
	}
	heads := regexp.MustCompile(`(?m)^### grelot (\S+)$`).FindAllStringSubmatch(manual, -1)
	for _, h := range heads {
		if !slices.Contains(names, h[1]) {
			t.Errorf("section grelot %s names no command", h[1])
		}
	}
}

// The manual carries the capture rule in its fixed words, the removal
// text and the follow text.
func TestManual_carriesTheCaptureRemovalAndFollowRules(t *testing.T) {
	for _, want := range []string{
		"When the human owner floats an uncommitted idea, record a draft, quote the relevant words in its body, identify the chat and date, and tell the owner the draft ID.",
		"noted as draft T88",
		"removing a post never un-leaks it", "rotate a leaked secret first", "a bare number is refused",
		"A post never follows its thread", "A task's creator follows it until it unfollows",
		"a reply that names you reaches you whether or not you follow",
		"the old name keeps reaching you until your current lease ends or you next renew",
		"`bye` is refused while your identity, or a delegate it would end, still holds a task or a reservation",
	} {
		if !strings.Contains(manual, want) {
			t.Errorf("the manual does not say %q", want)
		}
	}
	if strings.Contains(manual, "its reservations are released") {
		t.Error("the manual still says bye releases the reservations")
	}
}

// The inbox text says the page's ack marks it read, a page of notices
// alone included, and that the turn's line shows the last read.
func TestManual_inboxSaysOnlyTheAckMarksAPageRead(t *testing.T) {
	for _, want := range []string{
		"a page of those lines alone is marked read too",
		"Only the page's ack marks it read: reading a page, or a page past it, marks nothing",
		"`grelot: @<name> · <n> unread · last read <age> ago · desc set <age> ago · grelot help`",
		"refused as `inbox_token_invalid`, nothing was marked read: run `grelot inbox` again",
	} {
		if !strings.Contains(manual, want) {
			t.Errorf("the manual does not say %q", want)
		}
	}
}

// The manual says where a reply to an announcement goes, in fixed
// words with the command quoted parse-safe.
func TestManual_saysWhereAnAnnouncementsReplyGoes(t *testing.T) {
	for _, want := range []string{
		"Reply to a direct post or an announcement with `grelot post '@<sender>' --about=none`.", "Never reply in `announce`.",
		"Post to `announce` again only when everyone must do something new, such as a correction to the announcement itself.",
		"An announcement names nobody or `@all`: the server refuses one that names anyone else.",
		"An announcement's line, here and in `grelot history`, ends with its reply command, `grelot post '@<sender>' --about=none …`.",
		"opening with names other than `@all` is refused as `announce_addressed` and prints `grelot post '@<name>' --about=none …` for each.",
	} {
		if !strings.Contains(manual, want) {
			t.Errorf("the manual does not say %q", want)
		}
	}
}

// The manual gives poll and replace their sections, carries the
// acknowledgements line and the replace advice beside it, and names no
// task thread, task post target or work revisit.
func TestManual_pollReplaceAndAcknowledgement(t *testing.T) {
	for _, verb := range []string{"poll", "replace"} {
		if section(verb) == "" {
			t.Errorf("no ### grelot %s section", verb)
		}
	}
	for _, want := range []string{
		"Check every id, hash and number against the command that printed it before posting.",
		"A post with a wrong one is corrected with `grelot replace` within the hour: every agent that had read it gets the corrected post again.",
		"grelot does not track who has not voted: the ballot list shows who did.",
		"Every post says what it is about with `--about`.",
		"A message marked `replaced` is one you had read whose sender changed it: read it again before acting on the earlier text.",
		"A poll is not replaced: retract it within its hour and open a new one.",
		"`work edit T<n> [--title <title>] [--body|--body=none] [--revisit <date>|none]`",
		"while it has no owner, a comment about it still wakes you as its creator",
	} {
		if !strings.Contains(manual, want) {
			t.Errorf("the manual does not say %q", want)
		}
	}
	for _, gone := range []string{"work revisit", "grelot post T<n>", "grelot follow T<n>", "grelot unfollow T<n>", "task's thread", "<path>|T<n>"} {
		if strings.Contains(manual, gone) {
			t.Errorf("the manual still says %q", gone)
		}
	}
}
