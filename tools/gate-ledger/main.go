// gate-ledger keeps a history of what Gate's own records say, to be asked about. It reads Gate's files, writes only its own database and
// decides nothing: no build, receipt or release looks at it. Gate Ledger Stage 1, approved by Adrian on 25 December 2026.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/bogusyogi/rightkit/rundb/store"
)

const usage = `gate-ledger: a history of Gate's own records. It reads them and decides nothing.

  gate-ledger sync                       read what is new in Gate's home
  gate-ledger status [--digest | --json] what is known and what is missing; the digest is the same for the same records
  gate-ledger failures [--days N]        failures that come back, the most frequent first
  gate-ledger compare RUN_A RUN_B        two runs, phase by phase
  gate-ledger misses RUN                 what Cargo compiled in a run, and why
  gate-ledger trend CRATE [--days N]     how long a crate's steps took, day by day

  --home PATH   a Gate home to read, may be given again; otherwise GATE_HOME, then the home Gate recorded, then ~/.simple-gate
  --db FILE     the ledger, otherwise its fixed place in the account's home
  --sync        read what is new first
`

type options struct {
	homes      []string
	db         string
	days       int
	sync       bool
	digest     bool
	json       bool
	positional []string
}

type list []string

func (l *list) String() string     { return strings.Join(*l, " ") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func parseArgs(args []string) (options, error) {
	var o options
	f := flag.NewFlagSet("gate-ledger", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.Var((*list)(&o.homes), "home", "")
	f.StringVar(&o.db, "db", "", "")
	f.BoolVar(&o.json, "json", false, "")
	f.IntVar(&o.days, "days", 30, "")
	f.BoolVar(&o.sync, "sync", false, "")
	f.BoolVar(&o.digest, "digest", false, "")
	for len(args) > 0 { // options may stand before, between and after the names
		if err := f.Parse(args); err != nil {
			return o, err
		}
		if args = f.Args(); len(args) > 0 {
			o.positional, args = append(o.positional, args[0]), args[1:]
		}
	}
	if o.days < 1 {
		return o, errors.New("--days is a number of days, 1 or more")
	}
	return o, nil
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, errs io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprint(out, usage)
		return 0
	}
	refuse := func(err error) int { fmt.Fprintln(errs, "gate-ledger:", err); return 2 }
	verb := args[0]
	names, known := map[string]int{"sync": 0, "status": 0, "failures": 0, "compare": 2, "misses": 1, "trend": 1}[verb]
	if !known {
		return refuse(fmt.Errorf("no command %q; gate-ledger help lists them", verb))
	}
	o, err := parseArgs(args[1:])
	if err != nil {
		return refuse(err)
	}
	if len(o.positional) != names {
		return refuse(fmt.Errorf("%s takes %d name(s), not %d", verb, names, len(o.positional)))
	}
	if o.db == "" {
		if o.db, err = ledgerFile(); err != nil {
			return refuse(err)
		}
	}
	at, session, err := ledger(o, out), (*store.Session)(nil), error(nil)
	if verb == "sync" || o.sync {
		if session, err = syncNow(at, out); err != nil {
			fmt.Fprintln(errs, "gate-ledger:", store.Explain(o.db, err))
			return 1
		}
	} else if session, err = at.Read(context.Background()); err != nil {
		return refuse(store.Explain(o.db, err))
	}
	defer session.Close()
	db := session.DB
	if session.Snapshot && !o.json {
		fmt.Fprintf(out, "HISTORICAL: the ledger itself cannot be read. This is its verified snapshot of %s, and nothing newer is in it. A sync brings the rest.\n\n", session.At.UTC().Format(time.RFC3339))
	}
	switch verb {
	case "status":
		if o.json {
			err = statusJSON(session, out)
		} else {
			err = showStatus(db, out, o.digest)
		}
	case "failures":
		err = showFailures(db, out, o.days)
	case "compare":
		err = showCompare(db, out, o.positional[0], o.positional[1])
	case "misses":
		err = showMisses(db, out, o.positional[0])
	case "trend":
		err = showTrend(db, out, o.positional[0], o.days)
	}
	if err != nil {
		fmt.Fprintln(errs, "gate-ledger:", err)
		return 1
	}
	return 0
}

// syncNow reads what is new and says what else had to be done to the database.
func syncNow(at *store.Store, out io.Writer) (*store.Session, error) {
	fill, filled := at.Fill, time.Time{}
	at.Fill = func(ctx context.Context, db *sql.DB) error {
		err := fill(ctx, db)
		filled = time.Now()
		return err
	}
	session, report, err := at.Sync(context.Background())
	took := time.Since(filled).Milliseconds()
	if report.Recovered != "" {
		fmt.Fprintln(out, "an interrupted restore was ended:", report.Recovered)
	}
	if err != nil {
		return nil, err
	}
	if report.Restored != nil {
		fmt.Fprintf(out, "the ledger was damaged or gone and was made anew: %+v\n", *report.Restored)
	}
	if report.SnapshotProblem != nil {
		fmt.Fprintf(out, "WARNING: the import above is committed, but no snapshot of it could be made: %v\n", report.SnapshotProblem)
	} else if report.SnapshotMade {
		fmt.Fprintf(out, "a verified snapshot was made in %d ms, after the import\n", took)
	}
	return session, nil
}
