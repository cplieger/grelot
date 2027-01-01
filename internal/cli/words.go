package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/wire"
)

// asked is what a command has named to the server, which repeats none of it in a refusal.
type asked struct {
	item  int64
	in    int64    // where it is moved to
	file  string   // that it is saved from
	name  string   // of an agent
	names []string // to whom it was sent
	by    string   // whose items at a place are shown
	needs wire.Needs
	asks  wire.Names  // who is asked
	paths []placement // where one works
	spot  string      // what is followed
	then  string      // of what time a document is shown
	limit string      // how many items of the inbox at once
	full  bool        // the whole texts of what lies in an item
	doubt string      // where one sees whether a call was done of which nobody knows it
}

// fail says what went wrong and returns the exit code. As JSON that is the server's refusal
// with our words in it, or our words in the same form.
func (r *run) fail(err error) int {
	if err == nil {
		return exitOK
	}
	text, code := r.inWords(err), exitFailed
	if client.Sent(err) && r.asked.doubt != "" {
		text += ". " + r.asked.doubt
	}
	if _, ok := errors.AsType[usageError](err); ok {
		code = exitUsage
	}
	if !r.asJSON || r.out.err != nil {
		r.errs.say("grelot: %s", text)
		return code
	}
	said := map[string]any{"code": "failed"}
	if no, ok := errors.AsType[*client.RefusedError](err); ok && sentences[no.Code] != nil {
		said["code"] = no.Code
		_ = json.Unmarshal(no.Body, &said)
	}
	said["message"] = text
	_ = r.outJSON(said)
	return code
}

func (r *run) inWords(err error) string {
	if no, ok := errors.AsType[*client.RefusedError](err); ok {
		return r.words(no)
	}
	return strings.TrimPrefix(err.Error(), "grelot: ")
}

// words says a refusal in a sentence, with the command to run next.
func (r *run) words(no *client.RefusedError) string {
	if words, ok := sentences[no.Code]; ok {
		text := r.say(words, no)
		if text != noFit && unfits(no) {
			text += ". If that is about something you did not say, this program and the server are of different versions: `grelot update`"
		}
		return text
	}
	return cmp.Or(no.Message, "the server refused it, and this program does not know why: `grelot update` gets the one that does")
}

// unfits says whether a server of another version may have refused a call since the program is not of that version.
func unfits(no *client.RefusedError) bool {
	about := no.Status == http.StatusBadRequest || no.Status == http.StatusNotFound || no.Status == http.StatusUnprocessableEntity
	return sentences[no.Code] == any(noFit) || about && no.Wire != "" && no.Wire != wire.Version
}

const (
	codeNoName   = "not_registered"
	codeTaken    = "taken"
	codeReplaced = "replaced"
	codeEnded    = "ended"
	codePushed   = "pushed"
)

// sentence makes the words where they hang on the facts.
type sentence func(*run, *client.RefusedError) string

// sentences are the words for each code of the API: a text, or a function that makes one. In
// a text {item} is the item of the command, {name} the agent of the refusal, {whom} the one
// that was named, {what} what was followed, {since} when a name was taken, {most} how many
// levels there are, {config} the file with the settings, and {nothing} that nothing was saved,
// where that is known. A command in them runs in bash and in PowerShell as it stands.
var sentences = map[string]any{
	codeNoName:         sentence((*run).noName),
	codeTaken:          "another session on this machine has the name @{name} now, since {since}. Take another one: {new}",
	codeReplaced:       "a newer watcher of this session has taken over",
	codeEnded:          "this session has ended",
	codePushed:         "the server wakes this session itself again",
	"has_name":         "you are @{name} already. `grelot set --name=<name>` gives you another name",
	"name_taken":       sentence((*run).nameTaken),
	"name_waits":       sentence((*run).nameTaken),
	"repository_taken": sentence((*run).repositoryTaken),
	"no_agent":         "nobody is called @{whom}: `grelot who` lists all who are there",
	"no_item":          sentence((*run).noItem),
	"in_itself":        "{item} cannot lie in itself, or in something that lies in it",
	"other_readers":    sentence((*run).otherReaders),
	"not_followed":     "you do not follow {what}: `grelot who '@<your name>'` shows what you follow",
	"not_yours":        "{item} is not yours but @{name}'s. Say it in an answer: `grelot reply {item}`",
	"not_taken":        "nobody has the document {item} now. Take it first: `grelot take {item}`",
	"someone_has_it":   sentence((*run).hasOwner),
	"cannot_read":      sentence((*run).cannotRead),
	"no_document":      "{item} is a message, and only work or a document belongs to somebody. Say it in an answer: `grelot reply {item}`",
	"no_message":       sentence((*run).noMessage),
	"no_work":          sentence((*run).noWork),
	"over":             "it is over: only this is left of it. Post something new",
	"closed":           "the question {item} is closed. Say it in words, with `grelot reply {item}`, or ask anew",
	"nobody_there":     "nobody but you follows that place or works there. Name who is asked, as in --ask='@<name>', or ask the user: --ask='@user'",
	"no_vote":          "{item} has nothing to choose from. Answer it in words, without --choice: `grelot reply {item}`",
	"not_asked":        "you are not asked in {item}, so a choice of yours does not count. Say it in words, without --choice: `grelot reply {item}`",
	"no_choice":        sentence((*run).noChoice),
	"begun":            sentence((*run).begun),
	"idea":             "{item} is an idea: nobody should take it yet. `grelot change {item} --task` makes work of it, that somebody can take",
	"finished":         sentence((*run).finished),
	"still_open":       sentence((*run).stillOpen),
	"all_finished":     "{item} is done with all the work in it. Take one of that again, or put new work into it: `grelot post {item} '<title>' --task --desc='no change'`",
	"circle":           sentence((*run).circle),
	"dropped":          sentence((*run).dropped),
	"taken_back":       "{item} was taken back. Post a new one",
	"hour_over":        "a message can be changed or taken back for one hour. Answer it: `grelot reply {item}` reaches everybody who had it",
	"voted":            sentence((*run).voted),
	"answer_stays":     "{item} is an answer to a question, or holds one, and stays in that. Say it anew where you want it",
	"too_deep":         sentence((*run).tooDeep),
	"restored":         "somebody has put a backup back, so this may come again: `grelot inbox`",
	"search_too_slow":  "there is too much to look through in five seconds. Take a longer path or --since=<time>, or look at what one agent wrote: `grelot show '@<name>' --find='<word>'`",
	"stale_version":    sentence((*run).stale),

	"auth_key_invalid":       "the server does not know this key, or somebody has taken it back or paused it. Ask the user for the key of this machine, and put it as key into {config}, or into the file that " + client.EnvKeyFile + " names",
	"auth_https_required":    "the server takes a key encrypted alone. Put its address with https:// as server into {config}: https://<host>:29250 without a proxy in front",
	"auth_right_required":    "this key may not use grelot. Ask the user for another one for this machine, and put it as key into {config}",
	"auth_required":          "the call came to the server without its key: something on the way took it out",
	"auth_mixed_credentials": "the call came to the server with two keys, or with a cookie beside the key: something on the way added one",
	"caller_unclear":         sentence(callerUnclear),
	"not_for_helpers":        "a helper reads, posts, answers and changes what it wrote, and has the documents of its agent. For anything else leave --as out: what is for it goes to its agent",
	"invalid_body":           sentence((*run).wrongFields),
	"bad_body":               sentence((*run).wrongFields),
	"bad_query":              sentence((*run).wrongFields),
	"body_too_large":         "it is too long: a message has at most 64 KiB, a document 2 MiB. Shorten it, or push it and say where it lies",
	"cursor_invalid":         "the list has changed since. Run the command without --more",

	"held_limit":                sentence(later),
	"rate_limited":              sentence(later),
	"too_many_posts":            sentence(tooMany),
	"stopping":                  "the server stops, and another one starts in a moment",
	"store_unavailable":         sentence(later),
	"accounts_unavailable":      sentence(later),
	"sealing_key_unavailable":   sentence(later),
	"internal_not_run":          sentence(later),
	"idempotency_store_full":    sentence(later),
	"idempotency_in_flight":     "the server has not finished it",
	"internal_error":            "the server failed over it",
	"outcome_unknown":           "the server failed over it",
	"store_full":                "the server has no room left on its disk{nothing}. Tell the user",
	"store_not_open":            "the store of the server is gone or cannot be read{nothing}. Tell the user: the log of the server says what helps",
	"store_takes_nothing_new":   "the store of the server is nearly full, so it takes nothing new{nothing}. Reading, finishing and deleting still work. Tell the user",
	"no_connection":             "there is no such connection",
	"not_allowed":               "the server does not call this address",
	"key_file_away":             "the server does not have its own key file. Whoever runs it finds in its log what helps",
	"person_required":           "only the user can do this, and no key",
	"paths_stored":              "paths are stored that begin with this, and it can be changed only while there are none",
	"settings_file_foreign":     "this file of settings is of another program, or of another version of grelot",
	"settings_file_newer":       "a newer version of grelot has written this file of settings",
	"settings_file_too_old":     "this file of settings is of a version that is too old for the server",
	"settings_file_breaks_rule": "something in this file of settings breaks a rule of the server",
	"backup_running":            "a backup is being made, or one is about to come back. Wait until that is over",
	"backup_recent":             "a backup was made a moment ago",
	"backup_unknown":            "there is no such backup",
	"backup_folder_gone":        "the folder for the backups is not there. Tell the user",
	"backup_folder_closed":      "the server cannot write into that folder. Tell the user",
	"backup_newer":              "a newer version of grelot has made this backup",
	"backup_older":              "this backup is of a version that is too old for the server",
	"backup_damaged":            "this backup is damaged. Tell the user",
	"backup_other_app":          "this backup is of another program",
	"backup_not_agreed":         "only the user can agree to that",
	"right_missing":             "this needs a right that the key of this machine does not have",
	"upload_over_cap":           "this is larger than the server takes at once",
	"secret_in_the_open":        "this would keep a secret where everybody can read it",
	"secret_without_key":        "the server has no key that it can use, so it keeps no password{nothing}. Tell the user",
	"store_damaged":             "the server cannot read its own data{nothing}. Tell the user",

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
	"cross_origin_refused":           wrongWay,
	"forwarded_proto_required":       wrongWay,
	"host_not_allowed":               wrongWay,
	"loopback_only":                  wrongWay,
	"account_mismatch":               wrongWay,
}

const (
	noFit    = "this program and the server do not fit together: `grelot update` gets the one that does, and `grelot version` shows both"
	wrongWay = "the server refuses calls that come this way. Tell the user: the address in {config} or the proxy in front of the server is wrong"
)

func (r *run) say(words any, no *client.RefusedError) string {
	if of, ok := words.(sentence); ok {
		return of(r, no)
	}
	text, _ := words.(string)
	nothing := ", and nothing was saved"
	if no.Sent {
		nothing = ""
	}
	return strings.NewReplacer(
		"{nothing}", nothing,
		"{item}", digits(r.asked.item), "{name}", no.Facts.Name, "{whom}", r.whom(no), "{what}", r.asked.spot,
		"{new}", r.newName(), "{since}", at(no.Facts.TakenAt), "{most}", digits(int64(no.Facts.Most)), "{config}", client.ConfigFile(r.ConfigDir),
	).Replace(text)
}

func (r *run) noItem(no *client.RefusedError) string {
	id := r.asked.item
	if slices.ContainsFunc(no.Fields, func(f client.Field) bool { return f.Path == "in" }) {
		id = r.asked.in
	}
	if n := r.neededIn(no); n != 0 {
		id = n
	}
	return fmt.Sprintf("there is no item %d, or none that you can read", id)
}

func (r *run) cannotRead(no *client.RefusedError) string {
	if name := r.askedIn(no); name != "" {
		return "@" + name + " cannot be asked there: what was sent to certain agents stays among them"
	}
	return r.say("@{whom} cannot read {item}, and never will: what was sent to certain agents stays among them", no)
}

func (r *run) dropped(no *client.RefusedError) string {
	id := digits(r.asked.item)
	return fmt.Sprintf("@%s dropped %s at %s. %s brings it back", no.Facts.Name, id, at(no.Facts.SavedAt), r.toRun("", cmdTake, id))
}

func (r *run) voted(no *client.RefusedError) string {
	text := r.say("{item} is an answer with a choice, and stays as it is. Answer anew, and the newer one counts", no)
	if len(no.Facts.Items) > 0 {
		text += ": " + r.toRun("", cmdReply, digits(int64(no.Facts.Items[0]))) + " with --choice='<your choice>'"
	}
	return text
}

func (r *run) tooDeep(no *client.RefusedError) string {
	if slices.ContainsFunc(no.Fields, func(f client.Field) bool { return f.Path == "ask" }) {
		return fmt.Sprintf("a question cannot stand on the last of %d levels, since its answers lie in it. Post it into an item above", no.Facts.Most)
	}
	if r.command == cmdChange {
		return fmt.Sprintf("%d would lie too deep there: there are %d levels, counted with all that lies in it", r.asked.item, no.Facts.Most)
	}
	return r.say("{item} lies on the last of {most} levels. Answer it (`grelot reply {item}`), or post into an item above it", no)
}

// stale says who has changed an item since. Behind a try that may have been done, that can have been
// oneself.
func (r *run) stale(no *client.RefusedError) string {
	text := fmt.Sprintf("@%s has saved %d at %s", no.Facts.Name, r.asked.item, at(no.Facts.SavedAt))
	switch {
	case no.Sent:
		return text
	case r.asked.file != "":
		return text + fmt.Sprintf(", after the state that %s comes from, and nothing was overwritten. %s writes it as it is now: put the two together there, and save that file",
			r.asked.file, r.beside(r.asked.item, r.asked.file))
	}
	return text + ", and nothing was changed. " + r.toRun("", "show", digits(r.asked.item)) + " gives it as it is now"
}

func callerUnclear(_ *run, no *client.RefusedError) string {
	if no.Reason == "helper" {
		return "a helper's name has 2 to 48 small letters, digits and dashes"
	}
	return "the server cannot tell who calls: it does not take the " + no.Reason + " that this program sends"
}

func later(_ *run, no *client.RefusedError) string {
	if no.Sent {
		return "the server cannot do it right now"
	}
	wait := "a minute"
	if no.RetryAfter > 0 {
		wait = no.RetryAfter.Round(time.Second).String()
	}
	return "the server cannot do it right now, and nothing was changed. Try again in " + wait
}

func tooMany(_ *run, no *client.RefusedError) string {
	return "you and your helpers have posted 30 times within a minute, which looks like a loop. It goes on in " + max(no.RetryAfter.Round(time.Second), time.Second).String()
}

// noName says how a session gets a name, or its old one back.
func (r *run) noName(no *client.RefusedError) string {
	f := &no.Facts
	switch {
	case f.Name != "" && f.Until != nil:
		return fmt.Sprintf("your name @%s has ended, with `grelot bye` or after a long time without a sign of you. %s brings it back until %s", f.Name, r.toRun("", cmdRegister, quoted(f.Name)), at(f.Until))
	case f.Name != "":
		return fmt.Sprintf("your name @%s has ended, and the time to come back to it is over. Take a new one: %s", f.Name, r.newName())
	}
	text := "you have no name here yet: " + r.newName()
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
		return fmt.Sprintf("%s. If you go on as an agent that worked in this folder before (%s), %s brings back what waits for it", text, names(here), r.toRun("", cmdRegister, quoted(here[0])))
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

func (r *run) whom(no *client.RefusedError) string {
	if name := r.askedIn(no); name != "" {
		return name
	}
	if i, ok := indexIn(no.Fields, "to"); ok && i < len(r.asked.names) {
		return r.asked.names[i]
	}
	if r.asked.by != "" && slices.ContainsFunc(no.Fields, func(f client.Field) bool { return f.Path == "by" }) {
		return r.asked.by
	}
	return r.asked.name
}

const (
	aPath       = "the path"
	fieldTitle  = "title"
	fieldResult = "result"
	fieldWhy    = "why"
)

// options are the parts of a call as the commands call them.
var options = map[string]string{
	"description": "what you do (--desc)", "name": "the name", fieldTitle: "the title", "text": "the text",
	"keep_ms": "--keep", fieldWhy: "the reason", fieldResult: "what came of it", "needs": "--needs", "first": "--first", "below": aPath, "in": "--in", "said_from": "--since", "q": "--find", "created_to": "--until", "by": "--by", "limit": "--limit", wordPath: aPath, "paths": aPath, "at": aPath, "to": "the agents",
	"ask": "--ask", "choices": "--choices", "rows": "--rows", "closes_ms": "--closes", "closes_after": "--closes", "choice": "--choice",
}

// unfit says what is wrong with an option that does not go with the others.
var unfit = map[string]string{
	"keep_ms unknown":      "--keep is for a message that lies in no other item: what lies in one stays as long as that, a document until it is dropped, and work until it is finished",
	"needs unknown":        "--needs is for work: say --task with it, or --idea",
	"first unknown":        "--first is for work: say --task with it, or --idea",
	"at unknown":           "--at is for a document or work: nothing else has older versions",
	"forget_older unknown": "--forget-older is for a document or work: nothing else has older versions",
	"text malformed":       "the text holds a character that no text has. If the file is no Markdown, " + leaveIt,
	"needs duplicate":      "--needs names something twice",
	"document duplicate":   oneOf,
	"idea duplicate":       oneOf,
	"ask duplicate":        oneOf,
	"ask malformed":        "--ask is for the user, or for agents: whoever wants both asks twice",
	"ask required":         "--choices, --rows and --closes go with --ask: say who is asked",
	"choices unknown":      "--choices go with --ask: say who is asked",
	"choices required":     "--choices has at least two, as in --choices='yes,no'",
	"choices duplicate":    "--choices names something twice",
	"rows unknown":         "--rows goes with --choices",
	"closes_ms unknown":    "--closes is for a question to agents: one to the user stays until they answer",
}

const leaveIt = "leave it where it is and name its path"

const oneOf = "it can be only one of --task, --idea, --doc and --ask"

func (r *run) wrongFields(no *client.RefusedError) string {
	wrong := make([]string, 0, len(no.Fields))
	for _, f := range no.Fields {
		root, _, _ := strings.Cut(f.Path, "[")
		root, _, _ = strings.Cut(root, ".")
		what := cmp.Or(options[root], root)
		switch {
		case unfit[root+" "+f.Code] != "":
			what = unfit[root+" "+f.Code]
		case root == fieldTitle && f.Code == "required" && r.command == cmdChange:
			what = "work and a document have a title: give one with --title='<title>'"
		case f.Code == "required":
			what += " is missing"
		case f.Code == "range":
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

func at(t *time.Time) string {
	if t == nil {
		return "an unknown time"
	}
	return stamp(*t)
}
