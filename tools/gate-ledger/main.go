// gate-ledger keeps a history of what Gate's own records say, to be asked about. It reads Gate's files, writes only its own database and
// decides nothing: no build, receipt or release looks at it. Gate Ledger Stage 1, approved by Adrian on 25 December 2026.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const usage = `gate-ledger: a history of Gate's own records. It reads them and decides nothing.

  gate-ledger sync                       read what is new in Gate's home
  gate-ledger status [--digest]          what is known and what is missing; the digest is the same for the same records
  gate-ledger failures [--days N]        failures that come back, the most frequent first
  gate-ledger compare RUN_A RUN_B        two runs, phase by phase; --with FILE reads RUN_B from another ledger
  gate-ledger misses RUN                 what Cargo compiled in a run, and why
  gate-ledger trend CRATE [--days N]     how long a crate's steps took, day by day

  --home PATH   a Gate home to read, may be given again; otherwise GATE_HOME, then the home Gate recorded, then ~/.simple-gate
  --db FILE     the ledger, otherwise its fixed place in the account's home
  --sync        read what is new first
`

type options struct {
	homes      []string
	db, with   string
	days       int
	sync       bool
	digest     bool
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
	f.StringVar(&o.with, "with", "", "")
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
	if verb == "sync" || o.sync {
		if err := syncAll(o, out); err != nil {
			fmt.Fprintln(errs, "gate-ledger:", err)
			return 1
		}
		if verb == "sync" {
			return 0
		}
	}
	db, err := openToRead(o.db)
	if err != nil {
		return refuse(err)
	}
	defer db.Close()
	switch verb {
	case "status":
		err = showStatus(db, out, o.digest)
	case "failures":
		err = showFailures(db, out, o.days)
	case "compare":
		other := db
		if o.with != "" {
			if other, err = openToRead(o.with); err != nil {
				return refuse(err)
			}
			defer other.Close()
		}
		err = showCompare(db, other, out, o.positional[0], o.positional[1])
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
