package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// parserVersion is what the rows were read with. A record read by an older one is not read again: its rows stand as they were found.
const parserVersion = 1

// Outcomes that are final. Everything else is not known yet, and may be told later by a receipt.
const final = "('pass','fail','cancelled','refused','changed','not-run','timeout','interrupted')"

const schema = `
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
create table cursor (origin integer not null references origin, path text not null, generation integer not null, at integer not null, size integer not null, head text not null,
  parser integer not null, primary key (origin, path)) without rowid;
create table quarantine (id integer primary key, origin integer not null references origin, path text not null, why text not null, sha text not null, seen text not null,
  unique (origin, path, why, sha));
create trigger attempt_stands before update of outcome on attempt when old.outcome in ` + final + ` and new.outcome is not old.outcome begin select raise(abort, 'a finished attempt stands as it ended'); end;
create trigger attempt_kept before delete on attempt begin select raise(abort, 'an attempt is never removed'); end;
create trigger run_stands before update of outcome on run when old.outcome in ` + final + ` and new.outcome is not old.outcome begin select raise(abort, 'a finished run stands as it ended'); end;
create trigger run_kept before delete on run begin select raise(abort, 'a run is never removed'); end;
pragma user_version = 1;
`

func openStore(file, how string) (*sql.DB, error) {
	at := url.URL{Scheme: "file", Opaque: (&url.URL{Path: filepath.ToSlash(file)}).EscapedPath()}
	db, err := sql.Open("sqlite", at.String()+"?_pragma=busy_timeout(2000)&_pragma=foreign_keys(1)"+how)
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

// openToWrite opens the ledger, and makes it when there is none.
func openToWrite(file string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return nil, err
	}
	db, err := openStore(file, "&_pragma=journal_mode(wal)&_pragma=synchronous(normal)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		db.Close()
		return nil, plain(file, err)
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRow("pragma user_version").Scan(&version); err == nil && version == 0 {
		_, err = tx.Exec(schema)
	} else if err == nil && version != 1 {
		err = fmt.Errorf("it was made by another gate-ledger (version %d)", version)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		db.Close()
		return nil, plain(file, err)
	}
	return db, nil
}

// openToRead opens the ledger as the last sync left it.
func openToRead(file string) (*sql.DB, error) {
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("there is no ledger at %s yet: run gate-ledger sync", file)
	}
	db, err := openStore(file, "&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	var version int
	if err := db.QueryRow("pragma user_version").Scan(&version); err != nil || version != 1 {
		db.Close()
		return nil, plain(file, errors.Join(err, map[bool]error{true: fmt.Errorf("it is no ledger of this gate-ledger (version %d)", version)}[err == nil]))
	}
	return db, nil
}

// plain says what a database error means for the one who asked.
func plain(file string, err error) error {
	switch text := err.Error(); {
	case strings.Contains(text, "SQLITE_BUSY") || strings.Contains(text, "database is locked"):
		return fmt.Errorf("another sync is writing %s. Nothing was changed: ask again", file)
	case strings.Contains(text, "not a database") || strings.Contains(text, "disk image") || strings.Contains(text, "malformed"):
		return fmt.Errorf("%s is damaged. Move it away and sync again: it is made anew from Gate's records (%w)", file, err)
	}
	return fmt.Errorf("%s: %w. What was read before stays; sync again once that is mended", file, err)
}
