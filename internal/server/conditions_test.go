//go:build linux

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/wire"
)

// told are the lines of the log with one of these messages, each as its message and its code.
func (l *lab) told(which ...string) (all []string) {
	l.t.Helper()
	for line := range strings.Lines(l.log.String()) {
		var said struct{ Msg, Code, Helps, Name string }
		if err := json.Unmarshal([]byte(line), &said); err != nil {
			l.t.Fatal(err)
		}
		if slices.Contains(which, said.Msg) {
			all = append(all, strings.TrimSpace(said.Msg+" "+said.Code))
			if said.Msg == "condition.began" && said.Helps == "" {
				l.t.Errorf("%s: it does not say what helps", said.Code)
			}
		}
	}
	return all
}

// Every condition that the library can report has a word that helps.
func TestConditions_help(t *testing.T) {
	for _, code := range slices.Concat(backup.Conditions(), sqlitestore.Conditions(), []string{condNotOpen, condDamaged, condWords, condClock}) {
		if helps[code] == "" {
			t.Errorf("nobody says what helps against %s", code)
		}
	}
}

// "The log says each once when it begins and once when it ends": the folder of the backups is gone for two nights.
func TestConditions_backups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l := newLabIn(t, dir, true)
		defer l.end()
		time.Sleep(2 * beat)
		synctest.Wait()
		if got := l.told("backup.made", "condition.began"); !slices.Equal(got, []string{"backup.made"}) {
			t.Fatalf("the first start has said %v, want one backup", got)
		}
		l.log.Reset()
		l.register("ann", "eve")
		p := say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "a key"})
		say[wire.Posted](l, "ann", "POST", fmt.Sprintf("/api/items/%d/drop", p.Item.ID), wire.DropItem{})
		backups := filepath.Join(dir, "backups")
		if err := errors.Join(os.Rename(backups, backups+"-away"), os.WriteFile(backups, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		night := rule.Night(time.Now())
		time.Sleep(time.Until(night) + 26*time.Hour)
		synctest.Wait()
		if got, want := l.told("condition.began", "condition.ended", "store.rewrite.done", "store.check.done"), []string{"condition.began backup_failed", "store.rewrite.done", "store.check.done", "condition.began backup_late", "store.check.done"}; !slices.Equal(got, want) {
			t.Errorf("without the folder it says\n%v, want\n%v", got, want)
		}
		l.log.Reset()
		if err := errors.Join(os.Remove(backups), os.Rename(backups+"-away", backups)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		got := l.told("backup.made", "condition.began", "condition.ended")
		if len(got) == 3 {
			slices.Sort(got[1:])
		}
		if want := []string{"backup.made", "condition.ended backup_failed", "condition.ended backup_late"}; !slices.Equal(got, want) {
			t.Errorf("with the folder again it says %v, want %v", got, want)
		}
	})
}
