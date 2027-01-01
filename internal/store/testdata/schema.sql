CREATE TABLE agents(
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
CREATE TABLE asked(
  item integer not null references items(id) on delete cascade,
  who integer not null references agents(id) on delete no action,
  answered_at integer, -- when the newest answer came that counts
  waits integer not null default 1 check(waits in (0, 1)), -- for them: also again, when somebody else has said something to the user since
  choice text, -- for each row
  primary key(item, who)
) strict, without rowid;
CREATE TABLE clock(
  only integer primary key check(only = 1),
  ran_at integer not null,
  wiped_at integer, wiped_last_at integer, -- when the first and the last message was taken back whose words can still be somewhere in the file
  thinned_at integer, -- when the older versions of documents were last thinned out
  keeping text, -- how long things stay by what the ends were worked out with, null for the times at first
  mark text not null, -- another one after a backup was put back
  restored integer not null default 0 check(restored in (0, 1))
) strict;
CREATE TABLE connections(
  id integer primary key autoincrement,
  name text not null unique,
  template text not null,
  tool text not null, -- whose sessions it serves, on this machine
  machine integer not null references machines(id) on delete no action,
  active integer not null,
  server text not null, -- of its address, the one part of that which is shown
  shown text not null, -- what was typed and is no secret, as JSON
  secrets text not null, -- the names of all that is in sealed, which a backup has without it
  sealed text, -- the address and the keys
  binding integer not null, -- new with each sealed
  off_at integer, off_status integer, off_mark text, -- when its key was refused for good, by which answer, and which key that was
  revision integer not null,
  changed_at integer not null
) strict;
CREATE TABLE items(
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
CREATE TABLE machines(
  id integer primary key autoincrement,
  name text not null, -- what its key is called
  key text unique, -- the number of its key, null in a store that came from another server
  created_at integer not null
) strict;
CREATE TABLE moves(
  id integer primary key autoincrement,
  item integer not null references items(id) on delete cascade,
  happened_at integer not null,
  who integer references agents(id) on delete no action, -- null when it happened by itself
  what text not null check(what in ('taken', 'given', 'free', 'done', 'dropped', 'opened')),
  words text not null default '' -- what the user said with it
) strict;
CREATE TABLE names(
  name text primary key,
  agent integer not null references agents(id) on delete no action,
  until_at integer -- of an old name, and of one that waits for its agent; null for the name of today
) strict, without rowid;
CREATE TABLE needs(
  id integer primary key autoincrement,
  item integer not null references items(id) on delete cascade,
  needed integer, day_at integer, words text, -- needed stays when that item is gone after its year
  met_at integer, dropped_at integer,
  check((needed is not null) + (day_at is not null) + (words is not null) = 1)
) strict;
CREATE TABLE needs_first(
  code text not null,
  id text not null,
  since integer not null,
  primary key(code, id)
) strict, without rowid;
CREATE TABLE needs_mutes(
  code text not null,
  id text not null,
  mark text not null,
  muted_at integer not null,
  muted_by text not null,
  until_at integer,
  gone_at integer, person text not null default '',
  primary key(code, id)
) strict, without rowid;
CREATE TABLE needs_seen(
  person text not null primary key,
  seen_at integer not null
) strict, without rowid;
CREATE TABLE news(
  id integer primary key autoincrement,
  agent integer not null references agents(id) on delete no action,
  item integer not null references items(id) on delete cascade,
  why text not null, wakes integer not null check(wakes in (0, 1)), came_at integer not null,
  printed_at integer, page integer,
  unique(item, agent),
  check((printed_at is null) = (page is null))
) strict;
CREATE TABLE places(
  id integer primary key autoincrement,
  agent integer not null references agents(id) on delete no action,
  path text, item integer references items(id) on delete cascade,
  wakes integer not null check(wakes in (0, 1)), -- followed, or only worked at
  copy text, -- the working copy it stands for
  check((path is null) <> (item is null)),
  check(item is null or wakes = 1)
) strict;
CREATE TABLE receivers(
  item integer not null references items(id) on delete cascade,
  agent integer not null references agents(id) on delete no action,
  primary key(item, agent)
) strict, without rowid;
CREATE TABLE repositories(
  path text primary key,
  address text not null
) strict, without rowid;
CREATE TABLE settings_changes(id integer primary key autoincrement, at int not null, who text not null, section text not null, fields text not null) strict;
CREATE TABLE settings_secrets(section text not null, name text not null, binding int not null, text text, at int not null, primary key(section, name)) strict, without rowid;
CREATE TABLE settings_sections(name text primary key, body text not null, tag text not null, was text not null, mark text not null, who text not null, at int not null, offered text) strict, without rowid;
CREATE TABLE settings_unsaved(one int not null primary key check(one = 1), tag text not null) strict;
CREATE TABLE settingsapi_confirmed(
  effect text not null primary key,
  confirmed_at integer not null,
  confirmed_by text not null,
  seen_at integer not null,
  basis text not null
) strict, without rowid;
CREATE TABLE settingsapi_shorter(
  section text not null primary key,
  saved_at integer not null
, again_at integer not null default 0) strict, without rowid;
CREATE TABLE settingsapi_waits(
  effect text not null primary key,
  since integer not null
) strict, without rowid;
CREATE TABLE storewire_answers(
  call blob not null primary key check(length(call) = 32),
  expires_at integer not null,
  credential blob not null check(length(credential) = 32),
  request blob not null check(length(request) = 32),
  status integer not null,
  code text not null,
  run_id text not null,
  content_type text not null,
  etag text not null,
  location text not null,
  retry_after_ms integer not null,
  body blob not null
) strict;
CREATE TABLE versions(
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
CREATE INDEX agents_before on agents(machine, before) where before is not null;
CREATE INDEX agents_ends on agents(ends_at) where ended_at is null;
CREATE INDEX agents_here on agents(machine, tool);
CREATE UNIQUE INDEX agents_session on agents(machine, tool, session) where session is not null;
CREATE INDEX asked_open on asked(who, item) where waits = 1;
CREATE UNIQUE INDEX connections_serves on connections(tool, machine);
CREATE INDEX items_answers on items(answers, author) where answers is not null;
CREATE INDEX items_asks on items(root, closed_at) where asks = 1;
CREATE INDEX items_author on items(author, id);
CREATE INDEX items_begun on items(root) where state = 'open' and begun_at is not null;
CREATE INDEX items_called on items(called_at) where called_at is not null and user_at is null;
CREATE INDEX items_closes on items(closes_at) where closes_at is not null and closed_at is null;
CREATE INDEX items_documents on items(root) where document = 1 and state is null;
CREATE INDEX items_ends on items(ends_at) where ends_at is not null;
CREATE INDEX items_everyone on items(everyone, id, said_at, left_over) where everyone = 1;
CREATE INDEX items_first on items(id) where first = 1 and state in ('idea', 'open');
CREATE INDEX items_free on items(id) where state = 'open' and owner is null and ready_at is not null;
CREATE INDEX items_free_in on items(root) where state = 'open' and owner is null and ready_at is not null;
CREATE INDEX items_left on items(root) where left_over = 1 and (asks = 1 or state is not null);
CREATE INDEX items_left_by on items(author) where left_over = 1 and (asks = 1 or state is not null);
CREATE INDEX items_over on items(over_at) where over_at is not null;
CREATE INDEX items_owner on items(owner, state) where owner is not null;
CREATE INDEX items_parent on items(parent, state) where parent is not null;
CREATE INDEX items_path on items(path, id, said_at, state, left_over) where path is not null;
CREATE INDEX items_places on items(root) where left_over = 1 and asks = 0 and state is null;
CREATE INDEX items_root on items(root);
CREATE INDEX items_unbegun on items(id) where state = 'open' and begun_at is null;
CREATE INDEX items_unowned on items(free_at) where free_at is not null and state in ('idea', 'open');
CREATE INDEX items_untold on items(free_at) where free_at is not null and told_at is null;
CREATE INDEX items_work on items(root, state, rests_at) where state is not null;
CREATE INDEX moves_item on moves(item);
CREATE INDEX names_agent on names(agent);
CREATE INDEX needs_day on needs(day_at) where day_at is not null and met_at is null;
CREATE INDEX needs_item on needs(item);
CREATE INDEX needs_needed on needs(needed) where needed is not null;
CREATE INDEX news_new on news(agent, wakes desc, id) where printed_at is null;
CREATE INDEX news_page on news(agent, page) where page is not null;
CREATE INDEX places_agent on places(agent);
CREATE UNIQUE INDEX places_item on places(item, agent) where item is not null;
CREATE UNIQUE INDEX places_path on places(path, agent, wakes) where path is not null;
CREATE INDEX receivers_agent on receivers(agent, item);
CREATE INDEX storewire_answers_expires on storewire_answers(expires_at);
CREATE INDEX versions_aside on versions(aside_at);
