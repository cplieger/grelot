-- A time is a count of milliseconds in UTC. A row of agents is never deleted, so
-- what names an agent needs no index for that. Agent 1 is the user.
create table machines(
  id integer primary key autoincrement,
  name text not null, -- what its key is called
  key text unique, -- the number of its key, null in a store that came from another server
  created_at integer not null
) strict;

create table agents(
  id integer primary key autoincrement,
  name text not null, -- to show, its last one when somebody else has it now
  description text not null,
  machine integer references machines(id) on delete no action,
  environment text, system text, tool text, session text,
  before text, taken_at integer, -- the session that had the name before, and when it lost it
  heard_at integer not null,
  described_at integer not null, reminded_at integer,
  work_asked_at integer, -- when it was asked whether it still has its work
  asleep_at integer, -- since when nothing is there to wake it
  missed_at integer, -- the wake that brought no reaction
  turn_ends_at integer, -- of a turn that runs: when it counts no longer
  wake integer not null default 0, -- the number of its last wake
  got_wake integer not null default 0, -- the number of the last one that its watcher said it has
  signalled_at integer, -- when the last one was, until it has run its inbox
  ended_at integer,
  ends_at integer, -- the end of the name, and once it has ended the end of the wait for its agent
  page integer not null default 0, -- the last one its inbox gave out
  created_at integer not null,
  check(id = 1 or (machine is not null and tool is not null and ends_at is not null))
) strict;
create unique index agents_session on agents(machine, tool, session) where session is not null;
create index agents_here on agents(machine, tool);
create index agents_before on agents(machine, before) where before is not null;
create index agents_ends on agents(ends_at) where ended_at is null;
insert into agents(id, name, description, heard_at, described_at, created_at) values(1, 'user', '', 0, 0, 0);

-- Whom a name leads to. One key for all, so that nobody gets a name that still leads
-- to somebody else.
create table names(
  name text primary key,
  agent integer not null references agents(id) on delete no action,
  until_at integer -- of an old name, and of one that waits for its agent; null for the name of today
) strict, without rowid;
create index names_agent on names(agent);

create table items(
  id integer primary key autoincrement,
  root integer not null references items(id) on delete no action deferrable initially deferred,
  parent integer references items(id) on delete no action,
  answers integer references items(id) on delete set null,
  depth integer not null default 0 check(depth between 0 and 8),
  path text, everyone integer not null default 0 check(everyone in (0, 1)), -- neither, for a root: certain agents
  author integer not null references agents(id) on delete no action, helper text not null default '',
  sat_on integer references machines(id) on delete no action, sat_in text, -- where its author was when it was written: the machine, and its working copy of each repository
  owner integer references agents(id) on delete no action,
  document integer not null default 0 check(document in (0, 1)),
  state text check(state in ('idea', 'open', 'done', 'dropped')),
  was text check(was in ('idea', 'open')), -- what finished work was before, and is when it is opened again
  first integer not null default 0 check(first in (0, 1)),
  begun_at integer, finished_at integer,
  rests_at integer, -- when work was finished, later by all the time since then that the server was off
  ready_at integer, -- since when open work can start: nothing it needs or lies in stands in the way
  asks integer not null default 0 check(asks in (0, 1)), -- somebody is asked: a question
  rows integer, closes_at integer, closes_after integer, closed_at integer,
  all_at integer, enough_at integer, -- when the one who asked heard that all have answered, and that as many have as closes_after says
  keep integer, -- milliseconds
  opened_at integer, said_at integer not null, ends_at integer, -- of a root, and once it has ended when what is left of it goes
  over_at integer, -- of what is left of a root, when that ended, later by all the time since then that the server was off
  free_at integer, -- since when nobody has it: a document, or unfinished work
  freed_by integer references agents(id) on delete no action, freed_helper text not null default '', -- who made it so that it can be taken, nobody when the time did
  told_at integer, -- when those who follow the place heard that it is free
  called_at integer, user_at integer, -- of a root: when it was called out that nobody has it, and when the user was asked
  kept integer not null default 0 check(kept in (0, 1)),
  left_over integer not null default 0 check(left_over in (0, 1)),
  taken_back_at integer,
  created_at integer not null, revision integer not null default 1,
  -- the newest change: when, by whom, the state it was made from and the mark of the call
  changed_at integer, changed_by integer references agents(id) on delete no action, changed_from text, attempt text,
  saved_at integer, saved_by integer references agents(id) on delete no action, -- when title or text last changed, and who did it
  title_by integer references agents(id) on delete no action, text_by integer references agents(id) on delete no action, -- who wrote each of them, null for the author
  -- what lists and inboxes show of a document, so that none of them reads all of it
  beginning text generated always as (iif(document = 1, substr(text, 1, 4000), null)) stored,
  -- The long ones last: what stands before them is read without them.
  choices text, -- of a question what can be chosen, of an answer to one what was, for each row
  result text, title text not null, text text not null,
  -- what a search looks at, where that is more than lower() of the two
  title_fold text, text_fold text,
  check((parent is null) = (depth = 0)),
  check(root = 0 or (parent is null) = (root = id)), -- 0 until its own number is known, in the same save
  check((parent is null) or (path is null and everyone = 0)),
  check(path is null or everyone = 0),
  -- a document, work or a question: each has a rule of its own for who changes it and when it ends
  check(asks = 0 or (document = 0 and state is null)),
  check(document = 0 or state is null or (state = 'dropped' and owner is null)),
  check(keep is null or (document = 0 and state is null)),
  check((finished_at is null) = (coalesce(state, 'open') in ('idea', 'open'))),
  check(begun_at is null or owner is not null)
) strict;
create index items_root on items(root);
create index items_work on items(root, state, rests_at) where state is not null;
create index items_documents on items(root) where document = 1 and state is null;
create index items_asks on items(root, closed_at) where asks = 1;
create index items_parent on items(parent, state) where parent is not null;
create index items_closes on items(closes_at) where closes_at is not null and closed_at is null;
create index items_answers on items(answers, author) where answers is not null;
create index items_path on items(path, id, said_at, state, left_over) where path is not null;
create index items_left on items(root) where left_over = 1 and (asks = 1 or state is not null);
create index items_places on items(root) where left_over = 1 and asks = 0 and state is null; -- empty, for what lies in them
create index items_left_by on items(author) where left_over = 1 and (asks = 1 or state is not null);
create index items_everyone on items(everyone, id, said_at, left_over) where everyone = 1;
create index items_author on items(author, id);
create index items_owner on items(owner, state) where owner is not null;
create index items_first on items(id) where first = 1 and state in ('idea', 'open');
create index items_free on items(id) where state = 'open' and owner is null and ready_at is not null;
create index items_free_in on items(root) where state = 'open' and owner is null and ready_at is not null;
create index items_begun on items(root) where state = 'open' and begun_at is not null;
create index items_unbegun on items(id) where state = 'open' and begun_at is null;
create index items_called on items(called_at) where called_at is not null and user_at is null;
create index items_untold on items(free_at) where free_at is not null and told_at is null;
create index items_unowned on items(free_at) where free_at is not null and state in ('idea', 'open');
create index items_ends on items(ends_at) where ends_at is not null;
create index items_over on items(over_at) where over_at is not null;

-- What a document or work said before each save.
create table versions(
  id integer primary key autoincrement,
  item integer not null references items(id) on delete cascade,
  saved_at integer not null, saved_by integer not null references agents(id) on delete no action,
  title_by integer not null references agents(id) on delete no action, text_by integer not null references agents(id) on delete no action,
  aside_at integer not null, -- when another one took its place, later by all the time since then that the server was off
  revision integer not null, -- the last one with these words
  thinned integer not null default 0 check(thinned in (0, 1)), -- a night has looked at its day and kept it
  title text not null, size integer not null, text blob not null, -- packed with gzip, and size without that
  unique(item, revision)
) strict;
create index versions_aside on versions(aside_at);

create table receivers(
  item integer not null references items(id) on delete cascade,
  agent integer not null references agents(id) on delete no action,
  primary key(item, agent)
) strict, without rowid;
create index receivers_agent on receivers(agent, item);

create table asked(
  item integer not null references items(id) on delete cascade,
  who integer not null references agents(id) on delete no action,
  answered_at integer, -- when the newest answer came that counts
  waits integer not null default 1 check(waits in (0, 1)), -- for them: also again, when somebody else has said something to the user since
  choice text, -- for each row
  primary key(item, who)
) strict, without rowid;
create index asked_open on asked(who, item) where waits = 1;

create table needs(
  id integer primary key autoincrement,
  item integer not null references items(id) on delete cascade,
  needed integer, day_at integer, words text, -- needed stays when that item is gone after its year
  met_at integer, dropped_at integer,
  check((needed is not null) + (day_at is not null) + (words is not null) = 1)
) strict;
create index needs_item on needs(item);
create index needs_day on needs(day_at) where day_at is not null and met_at is null;
create index needs_needed on needs(needed) where needed is not null;

create table moves(
  id integer primary key autoincrement,
  item integer not null references items(id) on delete cascade,
  happened_at integer not null,
  who integer references agents(id) on delete no action, -- null when it happened by itself
  what text not null check(what in ('taken', 'given', 'free', 'done', 'dropped', 'opened')),
  words text not null default '' -- what the user said with it
) strict;
create index moves_item on moves(item);

create table places(
  id integer primary key autoincrement,
  agent integer not null references agents(id) on delete no action,
  path text, item integer references items(id) on delete cascade,
  wakes integer not null check(wakes in (0, 1)), -- followed, or only worked at
  copy text, -- the working copy it stands for
  check((path is null) <> (item is null)),
  check(item is null or wakes = 1)
) strict;
create unique index places_path on places(path, agent, wakes) where path is not null;
create unique index places_item on places(item, agent) where item is not null;
create index places_agent on places(agent);

-- Which repository a path below the root of all paths stands for.
create table repositories(
  path text primary key,
  address text not null
) strict, without rowid;

create table news(
  id integer primary key autoincrement,
  agent integer not null references agents(id) on delete no action,
  item integer not null references items(id) on delete cascade,
  why text not null, wakes integer not null check(wakes in (0, 1)), came_at integer not null,
  printed_at integer, page integer,
  unique(item, agent),
  check((printed_at is null) = (page is null))
) strict;
create index news_new on news(agent, wakes desc, id) where printed_at is null;
create index news_page on news(agent, page) where page is not null;

create table clock(
  only integer primary key check(only = 1),
  ran_at integer not null,
  wiped_at integer, wiped_last_at integer, -- when the first and the last message was taken back whose words can still be somewhere in the file
  thinned_at integer, -- when the older versions of documents were last thinned out
  shortened_at integer not null default 0, -- when somebody last made one of the times shorter: nothing from before it ends within a day of it
  keeping text, -- how long things stay by what the ends were worked out with, null for the times at first
  mark text not null, -- another one after a backup was put back
  restored integer not null default 0 check(restored in (0, 1))
) strict;
