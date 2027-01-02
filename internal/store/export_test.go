//go:build linux

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/rule"
)

// SearchLasts has a search end after another time, for the rest of a test.
func SearchLasts(t testing.TB, d time.Duration) {
	was := searchLasts
	searchLasts = d
	t.Cleanup(func() { searchLasts = was })
}

// SpareBy has the day of [settingsapi.SparedBefore] pass by the clock of a test.
func (s *Store) SpareBy(now func() time.Time) {
	s.spared = func(ctx context.Context, q sqlitestore.Queryer, section string) (time.Time, error) {
		from, _, err := sqlitestore.One(ctx, q, value[int64], "select max(saved_at, again_at) from settingsapi_shorter where section = ?", section)
		if err != nil || now().Sub(at(from)) >= settingsapi.SpareTime {
			return time.Time{}, err
		}
		saved, _, err := sqlitestore.One(ctx, q, value[int64], "select saved_at from settingsapi_shorter where section = ?", section)
		return at(saved), err
	}
}

// Keeping is how long things stay as of now.
func (s *Store) Keeping(ctx context.Context) (rule.Keeping, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (rule.Keeping, error) { return w.keeping(ctx) })
}

// Tables is what makes the tables.
func Tables() sqlitestore.Part { return part }

// EndName ends one name when its time is over, as EndNames does after it has looked
// which are due.
func (s *Store) EndName(ctx context.Context, id int64) (Gone, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Gone, error) { return w.endName(ctx, id) })
}

// EndRoot does the same for a root, as Sweep does.
func (s *Store) EndRoot(ctx context.Context, id int64) (bool, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (bool, error) { return w.end(ctx, id) })
}

// Restore puts a backup in the place of the file.
func Restore(ctx context.Context, c Config, backup string) error {
	return sqlitestore.Restore(ctx, c.library(), sqlitestore.Restoring{File: FileName, Backup: backup})
}

// Back goes back to what the last Restore has replaced.
func Back(ctx context.Context, c Config) error { return sqlitestore.Back(ctx, c.library(), "") }

// Confirm says that somebody has seen the settings of the open store.
func (s *Store) Confirm(ctx context.Context) error {
	return s.db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { return s.sections.ask(ctx, tx, false) })
}

// Confirm does it before the store is opened, as if nobody had to.
func Confirm(ctx context.Context, c Config) error {
	sections := NewSettings()
	set, err := sqlitestore.Open(ctx, c.with(sections))
	if err != nil {
		return err
	}
	db, err := set.DB(FileName)
	if err == nil {
		err = db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { return sections.ask(ctx, tx, false) })
	}
	return errors.Join(err, set.Close(ctx))
}

func Reset(ctx context.Context, c Config) error { return sqlitestore.Reset(ctx, c.library(), FileName) }

// Query is one on tables that grow.
type Query struct {
	SQL    string
	Tables []string
}

// Lists are the queries that run with every call, whatever the size of the store.
func Lists() map[string]Query {
	items, news, needs := []string{"items"}, []string{"items", "news"}, []string{"items", "needs"}
	return map[string]Query{
		"what lies at a path":           {listAt, items},
		"what is found at a path":       {finds(findAt, 2), items},
		"what was sent to one":          {listWith, append(items, "receivers")},
		"what is found with one":        {finds(findWith, 2), append(items, "receivers")},
		"what everyone was sent":        {listEveryone, items},
		"what is found with everyone":   {finds(findEveryone, 2), items},
		"what one wrote":                {listBy, append(items, "receivers")},
		"what is found by one":          {finds(findBy, 2), append(items, "receivers")},
		"what one has":                  {listHas, append(items, "receivers")},
		"what is found of what one has": {finds(findHas, 2), append(items, "receivers")},
		"what is one's own":             {listMine, items},
		"what is found of one's own":    {finds(findMine, 2), items},
		"a page of items":               {theseItems, append(items, "receivers")},
		"one item":                      {oneItem, append(items, "receivers")},
		"what lies in a root":           {insideRoot, append(items, "receivers")},
		"what lies in an item":          {insideItem, append(items, "receivers")},
		"how much in it is finished":    {finishedIn, items},
		"who has it":                    {readersOf, news},
		"who takes no part in it":       {takesNoPart, append(items, "places", "asked", "news")},
		"the versions of a document":    {versionsOf, []string{"versions"}},
		"the version of a time":         {versionAt, []string{"versions"}},
		"the versions that are over":    {oldVersions, []string{"versions"}},
		"the versions of a day":         {thinVersions, []string{"versions"}},
		"what one has put at a path":    {firstAt, items},
		"who sits elsewhere":            {awayFrom, news},
		"who got the same before":       {sentAlone, append(items, "receivers")},
		"whether nothing is there":      {nothingAt, items},
		"which work needs it":           {neededBy, append(needs, "receivers")},
		"the inbox":                     {newEntries, append(news, "receivers")},
		"the last page":                 {lastEntries, append(news, "receivers")},
		"what was printed":              {readNews, []string{"news", "agents"}},
		"what was printed before":       {rereadNews, []string{"news", "agents"}},
		"what is private":               {privateRoots, items},
		"the counts":                    {countUnread, append(news, "receivers")},
		"a wake":                        {takeWake, append(news, "receivers")},
		"the newest that wakes":         {newestWake, append(news, "receivers")},
		"an item for the rules":         {ruleItem, append(items, "receivers")},
		"what it lies in":               {upFrom, items},
		"who follows a path":            {placesAround, []string{"places"}},
		"who follows an item":           {followersOf, []string{"places"}},
		"who had it":                    {hadIt, news},
		"who had read it":               {takeNews, news},
		"who changed it last":           {lastChange, items},
		"who hears of it anew":          {forgetNews, news},
		"all that is moved":             {moveTree, items},
		"how deep it goes":              {deepestIn, items},
		"whether an answer would go":    {answerIn, append(items, "asked")},
		"what an end hangs on":          {endOfOne, items},
		"who has still to read":         {stillToRead, append(news, "receivers")},
		"what waits for one":            {waiting, append(news, "receivers")},
		"what is over":                  {overRoots, items},
		"the end of a root":             {endRoot, append(items, "news", "places", "receivers", "asked", "needs", "moves")},
		"what one owned":                {freeOwned, items},
		"who has a session":             {agentOf, []string{"agents"}},
		"whom a connection serves":      {servedBy, []string{"agents"}},
		"who can come back":             {agentsHere, []string{"agents"}},
		"which repository it is":        {otherRepository, []string{"agents", "places", "repositories"}},
		"who has a name":                {agentNamed, []string{"agents", "names"}},
		"who had a session":             {takenFrom, []string{"agents"}},
		"whose name is over":            {overNames, []string{"agents"}},
		"where one works and follows":   {placesOf, []string{"places"}},

		"the work an item lies in":          {workAbove, items},
		"the work in an item":               {partsOf, items},
		"what can start":                    {refreshReady, needs},
		"who has what can start":            {canStart, items},
		"whether nothing is left in it":     {emptied, items},
		"what waits for ever":               {stuckWork, append(needs, "receivers")},
		"what needed it":                    {meetNeed, needs},
		"what still needs it":               {needIt, needs},
		"whether work is moved":             {worksIn, items},
		"what its start waits for":          {startWaitsOn, needs},
		"what its end waits for":            {endWaitsOn, items},
		"finished work, open again":         {reopenWork, items},
		"what was dropped with it":          {takeBack, items},
		"dropped with all in it":            {dropUnfinished, items},
		"the next task at a path":           {nextFreeAt, append(items, "receivers")},
		"what waits at a path":              {waitingWorkAt, append(items, "receivers")},
		"the work of an agent":              {workOfAgent, append(items, "receivers")},
		"which days have come":              {overDays, needs},
		"where something is free for long":  {freeRoots, items},
		"what is free in a root":            {freeInRoot, items},
		"what nobody looks after":           {unkeptRoots, items},
		"what nobody took after the call":   {askedRoots, items},
		"what lost its owner with its name": {lostRoots, items},

		"what is left at a path":     {leftAt, items},
		"what is left with one":      {leftWith, append(items, "receivers")},
		"what is left with everyone": {leftEveryone, items},
		"what is left by one":        {leftBy, append(items, "receivers")},
		"what a root leaves":         {leftLines, append(items, "asked")},
		"what the user said in it":   {leftWords, append(items, "asked")},

		"which questions are over":        {overQuestions, items},
		"which of them something is in":   {overAbove, items},
		"which questions something is in": {openAbove, append(items, "asked")},
		"what one has answered":           {answersOf, items},
		"the last word in a question":     {lastIn, items},
		"who has answered":                {askedIn, append(items, "asked")},
		"how many questions wait for one": {waitForOne, append(items, "asked")},
	}
}
