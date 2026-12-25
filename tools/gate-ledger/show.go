package main

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/bogusyogi/rightkit/rundb"
	"github.com/bogusyogi/rightkit/rundb/store"
)

// each calls use for every row, with its columns as text and "unknown" for what is not known.
func each(db *sql.DB, use func([]string), query string, args ...any) error {
	rows, err := db.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return err
	}
	cells, into := make([]sql.NullString, len(names)), make([]any, len(names))
	for i := range cells {
		into[i] = &cells[i]
	}
	for rows.Next() {
		if err := rows.Scan(into...); err != nil {
			return err
		}
		row := make([]string, len(cells))
		for i, c := range cells {
			if row[i] = c.String; !c.Valid {
				row[i] = "unknown"
			}
		}
		use(row)
	}
	return rows.Err()
}

// table prints a query's rows under a heading, or what an empty answer means.
func table(db *sql.DB, out io.Writer, heading, empty, query string, args ...any) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	n := 0
	err := each(db, func(row []string) {
		if n++; n == 1 {
			fmt.Fprintln(w, heading)
		}
		fmt.Fprintln(w, strings.Join(row, "\t"))
	}, query, args...)
	if n == 0 && err == nil {
		fmt.Fprintln(w, empty)
	}
	return cmp.Or(err, w.Flush())
}

const when = `strftime('%Y-%m-%d %H:%MZ', `

// known are the questions of status: what it calls the answer, the heading, what an empty answer means, and the query.
var known = [][4]string{
	{"homes", "HOME\tLAST SYNC\tRUNS\tSTEPS\tBUILD ROWS\tLOGS\tLOG BYTES\tFIRST STEP", "no home was read yet", `select name, last_sync, (select count(*) from run where origin = o.id), (select count(*) from attempt where origin = o.id),
			(select count(*) from summary where origin = o.id), (select count(*) from log_ref where origin = o.id), (select coalesce(sum(size), 0) from log_ref where origin = o.id),
			(select ` + when + `min(asked), 'unixepoch') from attempt where origin = o.id) from origin o order by name`},
	{"runs", "\nRUNS THAT ENDED AS\tHOW MANY", "\nno runs", `select case when outcome != 'unknown' then outcome when source = 'jobs' then 'unknown: Gate kept its logs and no record of the run' else 'unknown: it has no end yet' end, count(*) from run group by 1 order by 2 desc`},
	{"steps", "\nSTEPS THAT ENDED AS\tHOW MANY\tWITHOUT A TIME\tWITHOUT A RUN\tWITHOUT A CRATE", "\nno steps", `select outcome, count(*), sum(seconds is null), sum(run is null), sum(crate is null) from attempt group by outcome order by 2 desc`},
	{"set_aside", "\nSET ASIDE\tHOW MANY\tFOR EXAMPLE", "\nnothing was set aside", `select substr(why, 1, 90), count(*), min(path) from quarantine group by 1 order by 2 desc limit 10`},
}

func showStatus(db *sql.DB, out io.Writer, digests bool) error {
	for _, q := range known {
		if err := table(db, out, q[1], q[2], q[3]); err != nil {
			return err
		}
	}
	fmt.Fprintln(out, "\nNot in Gate's records, so not here: when a step began waiting, how long linking took, signals, and any result that a later run of the same source replaced.")
	if !digests {
		return nil
	}
	all, err := contents(db)
	fmt.Fprintln(out, "digest", rundb.Digest(all))
	return err
}

// statusJSON is status for a program. Every value is a text, "unknown" where nothing is known.
func statusJSON(session *store.Session, out io.Writer) error {
	answer := map[string]any{"rundb": rundb.Version, "tables": tables, "historical": session.Snapshot}
	if session.Snapshot { // nothing newer is in it
		answer["snapshot_at"] = session.At.UTC().Format(time.RFC3339)
	}
	for _, q := range known {
		rows := [][]string{}
		if err := each(session.DB, func(row []string) { rows = append(rows, slices.Clone(row)) }, q[3]); err != nil {
			return err
		}
		answer[q[0]] = map[string]any{"columns": strings.Split(strings.ToLower(strings.TrimSpace(q[1])), "\t"), "rows": rows}
	}
	line, err := json.MarshalIndent(answer, "", "  ")
	fmt.Fprintln(out, string(line))
	return err
}

// contents is all that was imported, always in one order. Row numbers and the times of the syncs are left out.
func contents(db *sql.DB) (string, error) {
	var all strings.Builder
	for _, query := range []string{
		`select o.name, run_id, repo, folder, commit_sha, tree, route, workspaces, started, ended, outcome, reason, source from run r join origin o on o.id = r.origin order by 1, 2`,
		`select o.name, at, repo, commit_sha, outcome, worked_s, queued_s, forecast_s, units_compiled, units_fresh, workspaces, machine_fault, row_sha from summary s join origin o on o.id = s.origin order by 1, row_sha`,
		`select o.name, attempt_id, r.run_id, job, crate, step, phase, tool, toolchain, features, profile, a.commit_sha, a.tree, asked, a.ended, seconds, a.outcome, outcome_from, a.reason, exit_code, units_compiled, units_fresh,
			units_dirty, fresh_set, signature, signature_text, excerpt, log from attempt a join origin o on o.id = a.origin left join run r on r.id = a.run order by 1, 2`,
		`select o.name, attempt_id, seq, package, version, source, role, u.features, u.profile, state, u.reason from unit u join attempt a on a.id = u.attempt join origin o on o.id = a.origin order by 1, 2, 3`,
		`select * from fresh_set order by 1`,
		`select o.name, repo_key, tree, commit_sha, check_id, outcome, cached, seconds, seen_sha from preflight p join origin o on o.id = p.origin order by 1, 2, 3, 5, 9`,
		`select o.name, path, size, sha, complete, parser from log_ref l join origin o on o.id = l.origin order by 1, 2`,
		`select o.name, path, why, sha from quarantine q join origin o on o.id = q.origin order by 1, 2, 3, 4`,
	} {
		if err := each(db, func(row []string) { fmt.Fprintf(&all, "%q\n", row) }, query); err != nil {
			return "", err
		}
	}
	return all.String(), nil
}

func since(days int) float64 { return float64(time.Now().AddDate(0, 0, -days).Unix()) }

// showFailures says what came back. A later pass is told as that: whether the first was a flake needs the same inputs and the same load, and no record says so.
func showFailures(db *sql.DB, out io.Writer, days int) error {
	return table(db, out, "FAILED\tNO VERDICT\tCRATES\tHOMES\tLAST\tPASSED LATER\tERROR\tLOG", fmt.Sprintf("no failure in %d days", days), `
		with bad as (select *, coalesce(signature, 'none ' || coalesce(crate, '') || step) as same from attempt indexed by attempt_bad where outcome != 'pass' and outcome != 'not-run'
			and (outcome != 'unknown' or signature is not null) and asked > ?),
		one as (select same, sum(outcome != 'unknown') as failed, sum(outcome = 'unknown') as unproven, group_concat(distinct coalesce(crate, 'unknown')) as crates, count(distinct origin) as homes, max(asked) as last,
			max(id) as sample from bad group by same)
		select failed, unproven, substr(crates, 1, 60), homes, `+when+`last, 'unixepoch'),
			case when a.crate is null then 'unknown' when exists (select 1 from attempt b indexed by attempt_crate where b.crate = a.crate and b.step = a.step and b.origin = a.origin and b.outcome = 'pass' and b.asked > last) then 'yes' else 'no' end,
			substr(coalesce(a.signature_text, 'its log names no error: ' || a.step), 1, 110), a.log
		from one join attempt a on a.id = one.sample order by failed desc, unproven desc, last desc limit 25`, since(days))
}

type span struct{ from, to float64 }

type phase struct {
	steps, timed, compiled, fresh int
	sum                           float64
	spans                         []span
}

// busy is how long at least one of the steps ran: steps that ran side by side count once.
func (p *phase) busy() float64 {
	slices.SortFunc(p.spans, func(a, b span) int { return cmp.Compare(a.from, b.from) })
	total, end := 0.0, 0.0
	for _, s := range p.spans {
		if s.to > end {
			total += s.to - max(s.from, end)
			end = s.to
		}
	}
	return total
}

type oneRun struct {
	id                            int64
	name, home, outcome, commit   string
	started, ended, queued, wall  string
	phases                        map[string]*phase
	compiled, fresh, steps, timed int
}

// findRun is the run a name or its beginning stands for.
func findRun(db *sql.DB, name string) (*oneRun, error) {
	var found []*oneRun
	err := each(db, func(c []string) {
		r := &oneRun{name: c[1], home: c[2], outcome: c[3], commit: c[4], started: c[5], ended: c[6], wall: c[7], queued: c[8], phases: map[string]*phase{}}
		fmt.Sscan(c[0], &r.id)
		found = append(found, r)
	}, `select r.id, run_id, o.name, outcome, commit_sha, started, ended, cast(round((julianday(ended) - julianday(started)) * 86400) as integer) || ' s',
		(select iif(count(*) = 1, printf('%.1f s', max(queued_s)), null) from summary s where s.origin = r.origin and s.commit_sha = r.commit_sha
			and s.at between unixepoch(r.started) and unixepoch(r.ended) + 2)
		from run r join origin o on o.id = r.origin where run_id >= ?1 and run_id < ?1 || 'x' limit 5`, name)
	switch {
	case err != nil:
		return nil, err
	case len(found) == 0:
		return nil, fmt.Errorf("no run %s is known here", name)
	case len(found) > 1:
		return nil, fmt.Errorf("%s stands for more than one run: %s in %s, %s in %s", name, found[0].name, found[0].home, found[1].name, found[1].home)
	}
	return found[0], nil
}

func (r *oneRun) read(db *sql.DB) error {
	rows, err := db.Query(`select phase, seconds, ended, units_compiled, units_fresh from attempt where run = ?`, r.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var seconds, ended sql.NullFloat64
		var compiled, fresh int
		if err := rows.Scan(&name, &seconds, &ended, &compiled, &fresh); err != nil {
			return err
		}
		p := r.phases[name]
		if p == nil {
			p = &phase{}
			r.phases[name] = p
		}
		p.steps++
		p.compiled += compiled
		p.fresh += fresh
		r.steps, r.compiled, r.fresh = r.steps+1, r.compiled+compiled, r.fresh+fresh
		if seconds.Valid && ended.Valid {
			p.timed++
			r.timed++
			p.sum += seconds.Float64
			p.spans = append(p.spans, span{ended.Float64 - seconds.Float64, ended.Float64})
		}
	}
	return rows.Err()
}

var phases = []string{"setup", "lint", "app build", "test compile", "doctest", "test run", "package", "other", "unknown"}

func showCompare(db *sql.DB, out io.Writer, a, b string) error {
	var both [2]*oneRun
	for i, name := range []string{a, b} {
		r, err := findRun(db, name)
		if err == nil {
			err = r.read(db)
		}
		if err != nil {
			return err
		}
		both[i] = r
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	l, r := both[0], both[1]
	for _, line := range [][3]string{
		{"run", l.name, r.name}, {"home", l.home, r.home}, {"commit", l.commit, r.commit}, {"ended as", l.outcome, r.outcome}, {"start to end", l.wall, r.wall}, {"waited in line (matched by commit and time)", l.queued, r.queued},
		{"steps with a log / of them timed", fmt.Sprintf("%d / %d", l.steps, l.timed), fmt.Sprintf("%d / %d", r.steps, r.timed)},
		{"units Cargo compiled / found fresh", fmt.Sprintf("%d / %d", l.compiled, l.fresh), fmt.Sprintf("%d / %d", r.compiled, r.fresh)},
	} {
		fmt.Fprintln(w, strings.Join(line[:], "\t"))
	}
	fmt.Fprintln(w, "\nPHASE: time with a step running (all steps added up), compiled\t\t")
	tell := func(p *phase) string {
		switch {
		case p == nil:
			return "no step"
		case p.timed == 0:
			return fmt.Sprintf("unknown, %d compiled", p.compiled)
		}
		text := fmt.Sprintf("%.1f s (%.1f s), %d compiled", p.busy(), p.sum, p.compiled)
		if p.timed < p.steps {
			text += fmt.Sprintf(", %d of %d steps timed", p.timed, p.steps)
		}
		return text
	}
	for _, name := range phases {
		if l.phases[name] != nil || r.phases[name] != nil {
			fmt.Fprintf(w, "%s\t%s\t%s\n", name, tell(l.phases[name]), tell(r.phases[name]))
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if l.commit != r.commit {
		fmt.Fprintln(out, "\nThese are two different commits, so a difference in time may be a difference in work.")
	}
	fmt.Fprintln(out, "\nPhases overlap, so they do not add up to the run. Preflight and any wait between steps leave no step log and are not in them. A stored pass leaves no step log either: it is no test that ran.")
	return nil
}

func showMisses(db *sql.DB, out io.Writer, name string) error {
	r, err := findRun(db, name)
	if err != nil {
		return err
	}
	if err = r.read(db); err != nil {
		return err
	}
	fmt.Fprintf(out, "run %s in %s, %s: Cargo compiled %d units and found %d fresh, in %d steps\n\n", r.name, r.home, r.outcome, r.compiled, r.fresh, r.steps)
	const of = ` from unit u join attempt a on a.id = u.attempt where a.run = ? and u.state = 'compiled' `
	if err := table(db, out, "WHY\tUNITS", "nothing was compiled", `select case when u.reason is null then 'Cargo gives no reason: it had no earlier build of the unit, or its log is not verbose' when u.reason like 'the dependency%' then 'a dependency was rebuilt'
		when u.reason like 'the file%' then 'a file has changed' else substr(u.reason, 1, 100) end, count(*)`+of+`group by 1 order by 2 desc`, r.id); err != nil {
		return err
	}
	if err := table(db, out, "\nCOMPILED (a target, where the log names no package)\tVERSION\tAS\tTIMES\tFEATURES\tREASON", "", `select package, version, role, count(*), substr(coalesce(nullif(u.features, ''), 'none'), 1, 60), substr(coalesce(max(u.reason), 'none given'), 1, 90)`+of+
		`group by 1, 2, 3, 5 order by 4 desc, 1 limit 40`, r.id); err != nil {
		return err
	}
	return table(db, out, "\nCOMPILED WITH DIFFERENT FEATURES\tVERSION\tAS\tVARIANTS\tFEATURE LISTS", "\nnothing was compiled twice for its features", `select package, version, role || coalesce(', ' || u.profile, ''), count(distinct coalesce(u.features, '')),
		substr(group_concat(distinct '[' || replace(coalesce(u.features, ''), ',', ' ') || ']'), 1, 160)`+of+`and version is not null group by package, version, role, u.profile having count(distinct coalesce(u.features, '')) > 1 order by 4 desc, 1 limit 25`, r.id)
}

func showTrend(db *sql.DB, out io.Writer, crate string, days int) error {
	type key struct{ day, home, phase string }
	type day struct {
		seconds                        []float64
		steps, failed, compiled, fresh int
	}
	found := map[key]*day{}
	rows, err := db.Query(`select strftime('%Y-%m-%d', asked, 'unixepoch'), o.name, phase, seconds, outcome, units_compiled, units_fresh from attempt a join origin o on o.id = a.origin where crate = ? and asked > ?`, crate, since(days))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k key
		var seconds sql.NullFloat64
		var outcome string
		var compiled, fresh int
		if err := rows.Scan(&k.day, &k.home, &k.phase, &seconds, &outcome, &compiled, &fresh); err != nil {
			return err
		}
		d := found[k]
		if d == nil {
			d = &day{}
			found[k] = d
		}
		d.steps, d.compiled, d.fresh = d.steps+1, d.compiled+compiled, d.fresh+fresh
		if outcome == "fail" {
			d.failed++
		}
		if seconds.Valid {
			d.seconds = append(d.seconds, seconds.Float64)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(found) == 0 {
		fmt.Fprintf(out, "no step of %s in %d days\n", crate, days)
		return nil
	}
	var keys []key
	for k := range found {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int {
		return cmp.Or(strings.Compare(a.day, b.day), strings.Compare(a.home, b.home), strings.Compare(a.phase, b.phase))
	})
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "DAY (UTC)\tHOME\tPHASE\tSTEPS\tFAILED\tTIMED\tMEDIAN\tLONGEST\tUNITS COMPILED\tFRESH")
	for _, k := range keys {
		d := found[k]
		median, longest := "unknown", "unknown"
		if n := len(d.seconds); n > 0 {
			slices.Sort(d.seconds)
			median, longest = fmt.Sprintf("%.1f s", d.seconds[n/2]), fmt.Sprintf("%.1f s", d.seconds[n-1])
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%s\t%s\t%d\t%d\n", k.day, k.home, k.phase, d.steps, d.failed, len(d.seconds), median, longest, d.compiled, d.fresh)
	}
	return w.Flush()
}
