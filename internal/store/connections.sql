-- The tools that the server wakes itself. What a person typed for one lies sealed, but for what may be shown.
create table connections(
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
create unique index connections_serves on connections(tool, machine);
