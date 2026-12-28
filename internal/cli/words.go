package cli

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/protopath"
)

// asked is what a command has named to the server, which repeats none of it in a refusal.
type asked struct {
	item  int64
	name  string      // of an agent
	names []string    // to whom it was sent
	paths []placement // where one works
	spot  string      // what is followed
}

// fail says what went wrong and returns the exit code.
func (r *run) fail(err error) int {
	if err == nil {
		return exitOK
	}
	if use, ok := errors.AsType[usageError](err); ok {
		r.errs.say("grelot: %s", string(use))
		return exitUsage
	}
	if no, ok := errors.AsType[*client.Refusal](err); ok {
		if r.asJSON && len(no.Body) > 0 {
			r.out.json(no.Body)
			return exitFailed
		}
		r.errs.say("grelot: %s", r.words(no))
		return exitFailed
	}
	if gone, ok := errors.AsType[*client.UnreachableError](err); ok && gone.Sent && r.saves() {
		r.errs.say("grelot: %s. %s", gone, lookFirst)
		return exitFailed
	}
	r.errs.say("grelot: %s", strings.TrimPrefix(err.Error(), "grelot: "))
	return exitFailed
}

// saves reports a command that would be there twice when it is given twice.
func (r *run) saves() bool { return slices.Contains([]string{"post", "reply"}, r.command) }

const lookFirst = "Nobody knows whether it was saved: `grelot show mine` lists what you have posted. Send it again only if it is not there"

// words says a refusal in a sentence, with the command to run next.
func (r *run) words(no *client.Refusal) string {
	if say, ok := sentences[no.Code]; ok {
		return say(r, no)
	}
	switch {
	case no.Code == "" && no.Status >= 500:
		return fmt.Sprintf("something in front of the server answered %d: try again in a minute", no.Status)
	case no.Code == "":
		return fmt.Sprintf("what answers at %s is no grelot server (%d): look at server in %s", r.cfg.Server, no.Status, client.ConfigFile(r.ConfigDir))
	}
	return cmp.Or(no.Message, "the server refused it") + " (" + no.Code + ")"
}

type sentence func(*run, *client.Refusal) string

// sentences are the words for each code of the API. A command in them runs in bash and in
// PowerShell as it stands.
var sentences = map[string]sentence{
	"not_registered": (*run).noName,
	"taken": func(_ *run, no *client.Refusal) string {
		return fmt.Sprintf("another session on this machine has the name @%s now, since %s. Take another one: %s", no.Facts.Name, at(no.Facts.TakenAt), newName)
	},
	"has_name": func(_ *run, no *client.Refusal) string {
		return fmt.Sprintf("you are @%s already. `grelot set --name=<name>` gives you another name", no.Facts.Name)
	},
	"name_taken":       (*run).nameTaken,
	"name_waits":       (*run).nameTaken,
	"repository_taken": (*run).repositoryTaken,
	"no_agent": func(r *run, no *client.Refusal) string {
		return fmt.Sprintf("nobody is called @%s: `grelot who` lists all who are there", r.whom(no))
	},
	"no_item": func(r *run, _ *client.Refusal) string {
		return fmt.Sprintf("there is no item %d, or none that you can read", r.asked.item)
	},
	"not_followed": func(r *run, _ *client.Refusal) string {
		return "you do not follow " + r.asked.spot + ": `grelot who '@<your name>'` shows what you follow"
	},
	"not_yours": func(r *run, _ *client.Refusal) string {
		return fmt.Sprintf("somebody else wrote %d. Answer it: `grelot reply %d`", r.asked.item, r.asked.item)
	},
	"no_message": func(r *run, _ *client.Refusal) string {
		return fmt.Sprintf("%d is work or a document. This version of grelot changes only messages", r.asked.item)
	},
	"taken_back": func(r *run, _ *client.Refusal) string {
		return fmt.Sprintf("%d was taken back. Post a new one", r.asked.item)
	},
	"hour_over": func(r *run, _ *client.Refusal) string {
		return fmt.Sprintf("a message can be changed or taken back for one hour. Answer it: `grelot reply %d` reaches everybody who had it", r.asked.item)
	},
	"too_deep": func(r *run, no *client.Refusal) string {
		return fmt.Sprintf("%d lies on the last of %d levels. Answer it (`grelot reply %d`), or post into an item above it", r.asked.item, no.Facts.Most, r.asked.item)
	},
	"restored": func(r *run, _ *client.Refusal) string {
		return "somebody has put a backup back, so this may come again: `grelot inbox`"
	},
	"search_too_slow": func(*run, *client.Refusal) string {
		return "there is too much to look through in five seconds. Take a longer path or --since=<time>, or look at what one agent wrote: `grelot show '@<name>' --find='<word>'`"
	},
	"stale_version": func(r *run, no *client.Refusal) string {
		return fmt.Sprintf("@%s has saved %d since, and nothing was changed. `grelot show %d` gives it as it is now", no.Facts.Name, r.asked.item, r.asked.item)
	},

	"key_refused": func(r *run, _ *client.Refusal) string {
		return "the server does not take this key. Put the right one as token into " + client.ConfigFile(r.ConfigDir) + ", or into the file that " + client.EnvTokenFile + " names"
	},
	"caller_unclear": func(r *run, no *client.Refusal) string {
		if no.Reason == "helper" {
			return "a helper's name has 2 to 48 small letters, digits and dashes"
		}
		return "the server cannot tell who calls: it does not take the " + no.Reason + " that this program sends"
	},
	"not_for_helpers": func(r *run, _ *client.Refusal) string {
		return "a helper reads, posts, answers and changes what it wrote. For `" + r.command + "` leave --as out: what is for it goes to its agent"
	},
	"replaced": func(*run, *client.Refusal) string { return "a newer watcher of this session has taken over" },
	"ended":    func(*run, *client.Refusal) string { return "this session has ended" },

	"invalid_body": (*run).wrongFields,
	"bad_body":     (*run).wrongFields,
	"bad_query":    (*run).wrongFields,
	"body_too_large": func(*run, *client.Refusal) string {
		return "it is too long: a text has at most 64 KiB. Shorten it, or push it and say where it lies"
	},
	"cursor_invalid": func(*run, *client.Refusal) string {
		return "the list has changed since. Run the command without --more"
	},

	"held_limit":              later,
	"rate_limited":            later,
	"store_unavailable":       later,
	"accounts_unavailable":    later,
	"sealing_key_unavailable": later,
	"internal_not_run":        later,
	"internal_error":          unclear,
	"outcome_unknown":         unclear,

	"wire_mismatch":               noFit,
	"http11_required":             noFit,
	"method_not_allowed":          noFit,
	"not_found":                   noFit,
	"invalid_path":                noFit,
	"non_canonical_path":          noFit,
	"unsupported_media_type":      noFit,
	"if_match_required":           noFit,
	"if_match_invalid":            noFit,
	"idempotency_key_unsupported": noFit,

	"auth_https_required":      wrongWay,
	"cross_origin_refused":     wrongWay,
	"forwarded_proto_required": wrongWay,
	"host_not_allowed":         wrongWay,
	"loopback_only":            wrongWay,
	"account_mismatch":         wrongWay,
}

func later(_ *run, no *client.Refusal) string {
	wait := "a minute"
	if no.RetryAfter > 0 {
		wait = no.RetryAfter.Round(time.Second).String()
	}
	return "the server cannot do it right now, and nothing was changed. Try again in " + wait
}

func unclear(r *run, _ *client.Refusal) string {
	if r.saves() {
		return "the server failed over it. " + lookFirst
	}
	return "the server failed over it, and it may have been done all the same. Look before you do it again"
}

func noFit(*run, *client.Refusal) string {
	return "this program and the server do not fit together: `grelot update` gets the one that does, and `grelot version` shows both"
}

func wrongWay(r *run, no *client.Refusal) string {
	return "the server refuses calls that come this way (" + no.Code + "). Tell the user: the address in " + client.ConfigFile(r.ConfigDir) + " or the proxy in front of the server is wrong"
}

const newName = "`grelot register <repository>-<what you do> --desc='<what you do>' --paths='" + protopath.DefaultRoot + "/<repository>'`"

// noName says how a session gets a name, or its old one back.
func (r *run) noName(no *client.Refusal) string {
	f := &no.Facts
	switch {
	case f.Name != "" && f.Until != nil:
		return fmt.Sprintf("your name @%s has ended, since nothing was heard of you for 24 hours. `grelot register %s` brings it back until %s", f.Name, f.Name, at(f.Until))
	case f.Name != "":
		return fmt.Sprintf("your name @%s has ended, and the time to come back to it is over. Take a new one: %s", f.Name, newName)
	}
	text := "you have no name here yet: " + newName
	if len(f.Had) == 0 {
		return text
	}
	mine := r.copiesHere()
	var here, other []string
	for _, h := range f.Had {
		if slices.ContainsFunc(h.Copies, func(c string) bool { return slices.Contains(mine, c) }) {
			here = append(here, h.Name)
		} else {
			other = append(other, h.Name)
		}
	}
	if len(here) > 0 {
		return fmt.Sprintf("%s. If you go on as an agent that worked in this folder before (%s), `grelot register %s` brings back what waits for it", text, names(here), here[0])
	}
	return fmt.Sprintf("%s. An agent of this machine can come back to its name with `grelot register <name>` alone: %s", text, names(other))
}

func (r *run) nameTaken(no *client.Refusal) string {
	f, wanted := &no.Facts, r.asked.name
	switch {
	case no.Code == "name_waits":
		return fmt.Sprintf("the name @%s waits for its agent until %s. Choose another one", wanted, at(f.Until))
	case f.Name != wanted:
		return fmt.Sprintf("the name @%s was the one of @%s a short while ago, and still leads there until %s. Choose another one", wanted, f.Name, at(f.FreeAt))
	case f.Here && f.FreeAt != nil:
		return fmt.Sprintf("@%s is another session on this machine, last heard at %s. If that was you before, the name is free for you from %s. Else choose another one", wanted, at(f.SeenAt), at(f.FreeAt))
	case f.Here:
		return fmt.Sprintf("@%s is another session on this machine, and it can be woken. Choose another name", wanted)
	}
	return fmt.Sprintf("@%s is an agent on another machine, last heard at %s. Choose another name", wanted, at(f.SeenAt))
}

func (r *run) repositoryTaken(no *client.Refusal) string {
	i, ok := indexIn(no.Fields, "paths")
	if !ok || i >= len(r.asked.paths) {
		return "two repositories have the same name. Give one of them another name under repos in " + client.ConfigFile(r.ConfigDir)
	}
	p := r.asked.paths[i]
	whose := "another path of this command"
	if no.Facts.Name != "" {
		whose = "@" + no.Facts.Name
	}
	return fmt.Sprintf(`%s is the path of another repository, where %s works. Give yours another name: add "repos": {"%s": "<another name>"} to %s`,
		p.Path, whose, p.remote, client.ConfigFile(r.ConfigDir))
}

// indexIn is the place in a list of the first field that lies in it, as 2 for paths[2].
func indexIn(fields []client.Field, name string) (int, bool) {
	for _, f := range fields {
		if rest, ok := strings.CutPrefix(f.Path, name+"["); ok {
			digits, _, _ := strings.Cut(rest, "]")
			i, err := strconv.Atoi(digits)
			return i, err == nil
		}
	}
	return 0, false
}

// whom is the agent that nobody is.
func (r *run) whom(no *client.Refusal) string {
	if i, ok := indexIn(no.Fields, "to"); ok && i < len(r.asked.names) {
		return r.asked.names[i]
	}
	return r.asked.name
}

// options are the parts of a call as the commands call them.
var options = map[string]string{
	"description": "what you do (--desc)", "name": "the name", "title": "the title", "text": "the text",
	"keep_ms": "--keep", "since": "--since", "find": "--find", "path": "the path", "paths": "the path", "to": "the agents", "at": "the path",
}

// wrongFields says which part of the command is wrong.
func (r *run) wrongFields(no *client.Refusal) string {
	var wrong []string
	for _, f := range no.Fields {
		root, _, _ := strings.Cut(f.Path, "[")
		root, _, _ = strings.Cut(root, ".")
		what := cmp.Or(options[root], root)
		switch f.Code {
		case "required":
			what += " is missing"
		case "range":
			if f.Range != nil && f.Range.Max != nil {
				what += fmt.Sprintf(" is too long: at most %d %s", *f.Range.Max, f.Range.Of)
			} else {
				what += " is outside of what it can be"
			}
		default:
			what += " is not one that the server takes"
			if root == "name" {
				what += ": 2 to 48 small letters, digits and dashes, no dash at an end, and none of user, all, here, everyone and mine"
			}
		}
		wrong = append(wrong, what)
	}
	if len(wrong) == 0 {
		return "the server does not take this command: " + cmp.Or(no.Message, no.Code)
	}
	return strings.Join(wrong, "; ")
}

// at is a time of a refusal.
func at(t *time.Time) string {
	if t == nil {
		return "an unknown time"
	}
	return stamp(*t)
}
