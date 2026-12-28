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
	if no, ok := errors.AsType[*client.RefusedError](err); ok && r.asJSON && len(no.Body) > 0 {
		r.out.json(no.Body)
		return exitFailed
	}
	text := r.inWords(err)
	if gone, ok := errors.AsType[*client.UnreachableError](err); ok && gone.Sent && r.look() != "" {
		text += ". " + r.look()
	}
	r.errs.say("grelot: %s", text)
	if _, ok := errors.AsType[usageError](err); ok {
		return exitUsage
	}
	return exitFailed
}

// inWords is an error as a sentence without its full stop.
func (r *run) inWords(err error) string {
	if no, ok := errors.AsType[*client.RefusedError](err); ok {
		return r.words(no)
	}
	return strings.TrimPrefix(err.Error(), "grelot: ")
}

// look says where one sees whether a command was done of which nobody knows it, "" for one
// that can be given again.
func (r *run) look() string {
	switch r.command {
	case cmdPost, cmdReply:
		return "Nobody knows whether it was saved: `grelot show mine` lists what you have posted. Send it again only if it is not there"
	case cmdChange, "drop":
		return fmt.Sprintf("Nobody knows whether it was done: look with `grelot show %d`", r.asked.item)
	}
	return ""
}

// words says a refusal in a sentence, with the command to run next.
func (r *run) words(no *client.RefusedError) string {
	if words, ok := sentences[no.Code]; ok {
		return r.say(words, no)
	}
	switch {
	case no.Code == "" && no.Status >= 500:
		return fmt.Sprintf("something in front of the server answered %d: try again in a minute", no.Status)
	case no.Code == "":
		return fmt.Sprintf("what answers at %s is no grelot server (%d): look at server in %s", r.cfg.Server, no.Status, client.ConfigFile(r.ConfigDir))
	}
	return cmp.Or(no.Message, "the server refused it") + " (" + no.Code + ")"
}

// The codes that more than the words look at.
const (
	codeNoName   = "not_registered"
	codeTaken    = "taken"
	codeReplaced = "replaced"
	codeEnded    = "ended"
)

// sentence makes the words where they hang on the facts.
type sentence func(*run, *client.RefusedError) string

// sentences are the words for each code of the API: a text, or a function that makes one. In
// a text {item} is the item of the command, {name} the agent of the refusal, {whom} the one
// that was named, {what} what was followed, {since} when a name was taken, {most} how many
// levels there are, and {config} the file with the settings. A command in them runs in bash
// and in PowerShell as it stands.
var sentences = map[string]any{
	codeNoName:         sentence((*run).noName),
	codeTaken:          "another session on this machine has the name @{name} now, since {since}. Take another one: " + newName,
	codeReplaced:       "a newer watcher of this session has taken over",
	codeEnded:          "this session has ended",
	"has_name":         "you are @{name} already. `grelot set --name=<name>` gives you another name",
	"name_taken":       sentence((*run).nameTaken),
	"name_waits":       sentence((*run).nameTaken),
	"repository_taken": sentence((*run).repositoryTaken),
	"no_agent":         "nobody is called @{whom}: `grelot who` lists all who are there",
	"no_item":          "there is no item {item}, or none that you can read",
	"not_followed":     "you do not follow {what}: `grelot who '@<your name>'` shows what you follow",
	"not_yours":        "somebody else wrote {item}. Answer it: `grelot reply {item}`",
	"no_message":       "{item} is work or a document. This version of grelot changes only messages",
	"taken_back":       "{item} was taken back. Post a new one",
	"hour_over":        "a message can be changed or taken back for one hour. Answer it: `grelot reply {item}` reaches everybody who had it",
	"too_deep":         "{item} lies on the last of {most} levels. Answer it (`grelot reply {item}`), or post into an item above it",
	"restored":         "somebody has put a backup back, so this may come again: `grelot inbox`",
	"search_too_slow":  "there is too much to look through in five seconds. Take a longer path or --since=<time>, or look at what one agent wrote: `grelot show '@<name>' --find='<word>'`",
	"stale_version":    "@{name} has saved {item} since, and nothing was changed. `grelot show {item}` gives it as it is now",

	"key_refused":     "the server does not take this key. Put the right one as token into {config}, or into the file that " + client.EnvTokenFile + " names",
	"caller_unclear":  sentence(callerUnclear),
	"not_for_helpers": "a helper reads, posts, answers and changes what it wrote. For anything else leave --as out: what is for it goes to its agent",
	"invalid_body":    sentence((*run).wrongFields),
	"bad_body":        sentence((*run).wrongFields),
	"bad_query":       sentence((*run).wrongFields),
	"body_too_large":  "it is too long: a text has at most 64 KiB. Shorten it, or push it and say where it lies",
	"cursor_invalid":  "the list has changed since. Run the command without --more",

	"held_limit":              sentence(later),
	"rate_limited":            sentence(later),
	"store_unavailable":       sentence(later),
	"accounts_unavailable":    sentence(later),
	"sealing_key_unavailable": sentence(later),
	"internal_not_run":        sentence(later),
	"idempotency_in_flight":   sentence(later),
	"idempotency_store_full":  sentence(later),
	"internal_error":          sentence(unclear),
	"outcome_unknown":         sentence(unclear),
	"store_full":              "the server has no room left on its disk, and nothing was saved. Tell the user",
	"store_damaged":           "the server cannot read its own data, and nothing was saved. Tell the user",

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
	"idempotency_key_required":    noFit,
	"idempotency_key_invalid":     noFit,
	"idempotency_key_reused":      noFit,

	"idempotency_credential_changed": wrongWay,
	"auth_https_required":            wrongWay,
	"cross_origin_refused":           wrongWay,
	"forwarded_proto_required":       wrongWay,
	"host_not_allowed":               wrongWay,
	"loopback_only":                  wrongWay,
	"account_mismatch":               wrongWay,
}

const (
	noFit    = "this program and the server do not fit together: `grelot update` gets the one that does, and `grelot version` shows both"
	wrongWay = "the server refuses calls that come this way. Tell the user: the address in {config} or the proxy in front of the server is wrong"
	newName  = "`grelot register <repository>-<what you do> --desc='<what you do>' --paths='/workspace/<repository>'`"
)

// say fills in the words for a code.
func (r *run) say(words any, no *client.RefusedError) string {
	if of, ok := words.(sentence); ok {
		return of(r, no)
	}
	text, _ := words.(string)
	return strings.NewReplacer(
		"{item}", digits(r.asked.item), "{name}", no.Facts.Name, "{whom}", r.whom(no), "{what}", r.asked.spot,
		"{since}", at(no.Facts.TakenAt), "{most}", digits(int64(no.Facts.Most)), "{config}", client.ConfigFile(r.ConfigDir),
	).Replace(text)
}

func callerUnclear(_ *run, no *client.RefusedError) string {
	if no.Reason == "helper" {
		return "a helper's name has 2 to 48 small letters, digits and dashes"
	}
	return "the server cannot tell who calls: it does not take the " + no.Reason + " that this program sends"
}

func later(_ *run, no *client.RefusedError) string {
	wait := "a minute"
	if no.RetryAfter > 0 {
		wait = no.RetryAfter.Round(time.Second).String()
	}
	return "the server cannot do it right now, and nothing was changed. Try again in " + wait
}

func unclear(r *run, _ *client.RefusedError) string {
	return "the server failed over it. " + cmp.Or(r.look(), "Try it again")
}

// noName says how a session gets a name, or its old one back.
func (r *run) noName(no *client.RefusedError) string {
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

func (r *run) nameTaken(no *client.RefusedError) string {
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

func (r *run) repositoryTaken(no *client.RefusedError) string {
	i, ok := indexIn(no.Fields, "paths")
	if !ok || i >= len(r.asked.paths) {
		return "two repositories have the same name. Give one of them another name under repos in " + client.ConfigFile(r.ConfigDir)
	}
	p := r.asked.paths[i]
	whose := "another path of this command"
	if no.Facts.Name != "" {
		whose = "@" + no.Facts.Name
	}
	return fmt.Sprintf(`%s is the path of another repository, where %s works. Give yours another name: add "repos": {%q: "<another name>"} to %s`,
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
func (r *run) whom(no *client.RefusedError) string {
	if i, ok := indexIn(no.Fields, "to"); ok && i < len(r.asked.names) {
		return r.asked.names[i]
	}
	return r.asked.name
}

const aPath = "the path"

// options are the parts of a call as the commands call them.
var options = map[string]string{
	"description": "what you do (--desc)", "name": "the name", "title": "the title", "text": "the text",
	"keep_ms": "--keep", "since": "--since", "find": "--find", wordPath: aPath, "paths": aPath, "at": aPath, "to": "the agents",
}

// wrongFields says which part of the command is wrong.
func (r *run) wrongFields(no *client.RefusedError) string {
	wrong := make([]string, 0, len(no.Fields))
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
