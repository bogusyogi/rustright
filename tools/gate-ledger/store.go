package main

import (
	"context"
	"database/sql"
	"io"
	"strings"

	"github.com/bogusyogi/rightkit/rundb"
	"github.com/bogusyogi/rightkit/rundb/store"
)

// parserVersion is what the rows were read with. A record read by an older one is not read again: its rows stand as they were found.
const parserVersion = 1

// tables is the version of the tables below. 1 was a trial that no release had.
const tables = 2

// ledger is the database at a place, filled from the homes of these options. How it is opened, locked, saved and restored is rundb's.
func ledger(o options, out io.Writer) *store.Store {
	return &store.Store{Path: o.db, Version: tables, Schema: schema, Fill: func(_ context.Context, db *sql.DB) error { return syncAll(db, o, out) }}
}

// final is the outcomes that stand once recorded. Everything else is not known yet, and may be told later by a receipt.
var final = "('" + strings.Join(rundb.FinalOutcomes, "','") + "')"

var schema = `
create table origin (id integer primary key, name text not null unique, home text not null, first_sync text not null, last_sync text not null);
create table run (id integer primary key, origin integer not null references origin, run_id text not null,
  repo text, folder text, commit_sha text, tree text, route text, workspaces text, started text, ended text, outcome text not null, reason text,
  source text not null, unique (origin, run_id));
create table summary (id integer primary key, origin integer not null references origin, at real not null, repo text, commit_sha text, outcome text not null,
  worked_s real, queued_s real, forecast_s real, units_compiled integer, units_fresh integer, workspaces text, machine_fault text, row_sha text not null,
  unique (origin, row_sha));
create table attempt (id integer primary key, origin integer not null references origin, attempt_id text not null, run integer references run,
  job text not null, crate text, step text not null, phase text not null, tool text, toolchain text, features text, profile text, commit_sha text, tree text,
  asked real not null, ended real, seconds real, outcome text not null, outcome_from text, reason text, exit_code integer,
  units_compiled integer not null default 0, units_fresh integer not null default 0, units_dirty integer not null default 0, fresh_set text,
  signature text, signature_text text, excerpt text, log text not null, unique (origin, attempt_id));
create index attempt_run on attempt (run);
create index attempt_crate on attempt (crate, asked);
create index attempt_job on attempt (origin, job);
create index attempt_seen on attempt (origin, asked);
create index attempt_state on attempt (outcome, seconds, run, crate);
create index attempt_bad on attempt (asked) where outcome != 'pass' and outcome != 'not-run';
create index attempt_open on attempt (asked) where outcome = 'unknown';
create index run_commit on run (origin, commit_sha);
create index attempt_signature on attempt (signature, asked) where signature is not null;
create table unit (attempt integer not null references attempt, seq integer not null, package text not null, version text, source text, role text, features text,
  profile text, state text not null, reason text, primary key (attempt, seq)) without rowid;
create table fresh_set (sha text primary key, packages text not null) without rowid;
create table preflight (id integer primary key, origin integer not null references origin, repo_key text not null, tree text not null, commit_sha text, check_id text not null,
  outcome text not null, cached integer not null, seconds real, seen_sha text not null, unique (origin, repo_key, tree, check_id, seen_sha));
create table log_ref (origin integer not null references origin, path text not null, size integer not null, sha text not null, complete integer not null,
  parser integer not null, open integer not null, primary key (origin, path)) without rowid;
create index log_open on log_ref (origin) where open = 1;
create index attempt_log on attempt (origin, log);
create table cursor (origin integer not null references origin, path text not null, generation integer not null, at integer not null, size integer not null, head text not null, before text not null,
  parser integer not null, primary key (origin, path)) without rowid;
create table quarantine (id integer primary key, origin integer not null references origin, path text not null, why text not null, sha text not null, seen text not null,
  unique (origin, path, why, sha));
create trigger attempt_stands before update of outcome on attempt when old.outcome in ` + final + ` and new.outcome is not old.outcome begin select raise(abort, 'a finished attempt stands as it ended'); end;
create trigger attempt_kept before delete on attempt begin select raise(abort, 'an attempt is never removed'); end;
create trigger run_stands before update of outcome on run when old.outcome in ` + final + ` and new.outcome is not old.outcome begin select raise(abort, 'a finished run stands as it ended'); end;
create trigger run_kept before delete on run begin select raise(abort, 'a run is never removed'); end;
`
