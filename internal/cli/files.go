package cli

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/cplieger/grelot/internal/jsonfile"
	"github.com/cplieger/grelot/internal/statefile"
	"github.com/cplieger/grelot/internal/wire"
)

// origin is what the first line of a file says that show --to wrote.
type origin struct {
	line string // with its end
	tag  string // the state that the text is from
	sum  string // of the text
	item int64
}

const lineBegins = "<!-- grelot "

var firstLines = regexp.MustCompile("^" + lineBegins + `(\d+) ([A-Za-z0-9_.:-]+) ([0-9a-f]{16}) ([0-9a-f]{16}) -->\r?\n`)

// errLine is a first line that says something else than show --to has written.
var errLine = errors.New("its first line was changed")

// firstOf reads the first line of a text, nil where it is not one of ours. A sum over all that it says
// shows that nobody has written another state or another item into it.
func firstOf(text string) (*origin, error) {
	if !strings.HasPrefix(text, lineBegins) {
		return nil, nil //nolint:nilnil // a text without such a line is no mistake
	}
	m := firstLines.FindStringSubmatch(text)
	if len(m) != 5 || m[4] != sum(m[1]+" "+m[2]+" "+m[3]) || firstLines.MatchString(text[len(m[0]):]) {
		return nil, errLine
	}
	return &origin{line: m[0], item: number(m[1]), tag: m[2], sum: m[3]}, nil
}

func newLine(id int64, tag, text string) string {
	says := fmt.Sprintf("%d %s %s", id, tag, sum(text))
	return lineBegins + says + " " + sum(says) + " -->\n"
}

// sum is the same for two texts that would be saved as one.
func sum(text string) string {
	s := sha256.Sum256([]byte(strings.ReplaceAll(text, "\r\n", "\n")))
	return hex.EncodeToString(s[:8])
}

// writeOut writes an item and each document in it as files into a folder. What somebody has changed
// in one of them and not saved is never written over.
func (r *run) writeOut(ctx context.Context, id int64, folder string) error {
	then, err := r.then()
	if err != nil {
		return err
	}
	var top wire.Shown
	if _, err = r.ask(ctx, get(itemPath(id), "at", then), &top); err != nil {
		return err
	}
	var all []int64
	if then == "" { // of an older version nothing else is there
		all, err = r.documentsIn(ctx, &top)
	}
	if err != nil {
		return err
	}
	files := struct {
		Written []string `json:"written"`
		Left    []string `json:"left,omitempty"`
	}{Written: []string{}}
	var file, why string
	var reasons []string
	if !top.Item.TakenBack { // it has no text any more, and a file can be the last copy of it
		all = append([]int64{id}, all...)
	}
	for _, id := range all {
		file, why, err = r.writeItem(ctx, id, &top, folder)
		switch {
		case err != nil:
			return err
		case why != "":
			files.Left, reasons = append(files.Left, file), append(reasons, why)
		default:
			files.Written = append(files.Written, file)
		}
	}
	if r.asJSON {
		err = r.outJSON(files)
	} else {
		r.status(top.Status)
		err = r.asItWas(ctx, &top)
		if err != nil {
			return err
		}
		r.wrote(&top, files.Written)
	}
	for i, file := range files.Left {
		r.errs.say("grelot: %s is left as it is: %s", file, reasons[i])
	}
	if err == nil && len(files.Left) > 0 {
		err = &exitError{exitFailed}
	}
	return err
}

// documentsIn are the documents in an opened item, at every level.
func (r *run) documentsIn(ctx context.Context, top *wire.Shown) (all []int64, err error) {
	for part := *top; ; {
		for i := range part.Inside {
			if in := &part.Inside[i]; in.Document && in.State == "" {
				all = append(all, int64(in.ID))
			}
		}
		if part.Next == 0 {
			return all, nil
		}
		c := get(itemPath(int64(top.Item.ID)), "after", digits(int64(part.Next)))
		c.Passive, part = true, wire.Shown{}
		if _, err := r.ask(ctx, c, &part); err != nil {
			return nil, err
		}
	}
}

func (r *run) wrote(top *wire.Shown, files []string) {
	if top.Item.TakenBack {
		r.out.say("%d was taken back, and is not written.", top.Item.ID)
	}
	for _, file := range files {
		r.out.say("Written: %s", file)
	}
	if len(files) == 0 {
		return
	}
	id := digits(int64(top.Item.ID))
	if name := filepath.Base(files[0]); len(files) > 1 || !strings.HasPrefix(name, id+"-") {
		id, _, _ = strings.Cut(name, "-")
	}
	otherwise := fmt.Sprintf("change %s and --file, with the path in the quotes that your shell wants", id)
	r.out.say("Save one back with its number, as in %s. Leave its first line as it is.", r.toRun(otherwise, cmdChange, id, opt("file", files[0])))
}

// writeItem writes one item, and says why it did not when the file there is not one to write over.
// The text of the one that was opened is there already.
func (r *run) writeItem(ctx context.Context, id int64, top *wire.Shown, folder string) (file, why string, err error) {
	got := top
	if id != int64(top.Item.ID) {
		c := get(itemPath(id), "limit", "1")
		c.Passive, got = true, &wire.Shown{}
		if _, err = r.ask(ctx, c, got); err != nil {
			return "", "", err
		}
	}
	file = filepath.Join(folder, fileName(&got.Item.Item))
	was, why, current, err := r.there(file, got)
	if err != nil || why != "" || current {
		return file, why, err
	}
	switch err = statefile.Replace(file, was, []byte(newLine(id, got.Tag, got.Item.Text)+got.Item.Text)); {
	case errors.Is(err, statefile.ErrChanged):
		return file, err.Error(), nil
	case err != nil:
		return file, "", fmt.Errorf("%s cannot be written: %w", file, err)
	}
	return file, "", nil
}

// there looks at what lies where an item is to be written, nil for nothing: why it has to be left as it
// is, or that it is current already.
func (r *run) there(file string, now *wire.Shown) (was []byte, why string, current bool, err error) {
	info, err := os.Lstat(file)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, "", false, nil
	case err == nil && !info.Mode().IsRegular():
		return nil, "it is no file, but leads elsewhere", false, nil
	}
	if err == nil {
		was, err = statefile.Read(file, int64(maxRead(maxDocument)))
	}
	if err != nil {
		return nil, "", false, fmt.Errorf("%s cannot be read: %w", file, err)
	}
	why, current = r.standing(string(jsonfile.Text(was)), now, file)
	return was, why, current, nil
}

func (r *run) standing(text string, now *wire.Shown, file string) (why string, current bool) {
	id := int64(now.Item.ID)
	f, err := firstOf(text)
	switch {
	case err != nil:
		return err.Error() + ". " + r.beside(id, file) + " writes what grelot has beside it", false
	case f == nil || f.item != id:
		return "it is not one that grelot wrote for this item", false
	case sum(text[len(f.line):]) != f.sum:
		return fmt.Sprintf("somebody has changed it and not saved it. %s saves it, and %s writes what grelot has beside it",
			r.toRun(fmt.Sprintf("change %d with --file", id), cmdChange, digits(id), opt("file", file)), r.beside(id, file)), false
	case f.tag == now.Tag: // of that state it can hold an older version
		return "", f.sum == sum(now.Item.Text)
	}
	before, epoch := wire.Tag(f.tag).Parts()
	count, same := wire.Tag(now.Tag).Parts()
	if epoch != same {
		return "a backup was put back into grelot since, so the file can be the newer one. " + r.beside(id, file) + " writes what grelot has beside it", false
	}
	return "", before > count
}

// beside is the command that writes an item into a folder beside a file of it.
func (r *run) beside(id int64, file string) string {
	folder := filepath.Join(filepath.Dir(file), digits(id)+"-now")
	return r.toRun(fmt.Sprintf("show %d with --to and another folder", id), "show", digits(id), opt("to", folder))
}

// remark gives a file that was saved its new first line, so that it can be saved again. What
// somebody has written into it since stays, and still counts as not saved, also when they write just
// now: then it takes what stands there by then.
func remark(file string, was *origin, tag, saved string) (err error) {
	for range 2 {
		if err = remarkOnce(file, was, tag, saved); !errors.Is(err, statefile.ErrChanged) {
			return err
		}
	}
	return err
}

func remarkOnce(file string, was *origin, tag, saved string) error {
	file, err := filepath.EvalSymlinks(file)
	if err != nil {
		return err
	}
	data, err := statefile.Read(file, int64(maxRead(maxDocument)))
	if err != nil {
		return err
	}
	text := string(jsonfile.Text(data))
	f, err := firstOf(text)
	if err != nil {
		return err
	}
	if f == nil || f.item != was.item || f.tag != was.tag {
		return errors.New("its first line is another one by now")
	}
	line := newLine(f.item, tag, saved)
	if strings.HasSuffix(f.line, "\r\n") {
		line = strings.TrimSuffix(line, "\n") + "\r\n"
	}
	return statefile.Replace(file, data, []byte(line+text[len(f.line):]))
}

// fileName is the name of the file of an item, right on every system: its number and its title in
// small letters, digits and hyphens.
func fileName(i *wire.Item) string {
	words := strings.FieldsFunc(strings.ToLower(i.Title), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	title, number := cmp.Or(strings.Join(words, "-"), "item"), digits(int64(i.ID))
	most := 80 - len(number+"-.md")
	return number + "-" + strings.Trim(title[:min(len(title), most)], "-") + ".md"
}

// savedFrom gives a file that a change came from its new first line, once the change is saved.
func (r *run) savedFrom(c *changing, was *origin, got *wire.Posted, err error) error {
	if ended, ok := errors.AsType[*exitError](err); err != nil && (!ok || ended.code != exitOK) {
		return err
	}
	if lost := remark(c.file, was, got.Tag, c.text); lost != nil {
		r.errs.say("grelot: %d is saved, but %s cannot have its new first line: %s. Before you change it again, write it anew: %s",
			got.Item.ID, c.file, lost, r.beside(int64(got.Item.ID), c.file))
		return &exitError{exitFailed}
	}
	return err
}
