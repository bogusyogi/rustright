package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// published records only what the public source actually returned. Go's
// latest endpoint does not enumerate all historical versions.
type published struct {
	released  time.Time // publication of the latest npm version, when an exact age selector needs it
	offered   []string
	withdrawn map[string]bool
	latest    string
	revisions map[string]string
	resolved  string // version the proxy assigned a tool revision
	complete  bool
	why       string
}

var (
	publicCrate  = regexp.MustCompile("^rightkit(-[a-z0-9_-]+)?$")
	publicNPM    = regexp.MustCompile("^@rightkit/[a-z0-9][a-z0-9._-]*$")
	goProxy      = "https://proxy.golang.org/"
	publicModule = regexp.MustCompile(`^github\.com/bogusyogi/rightkit(?:/[a-z0-9][a-z0-9._/-]*)?$`)
	fullRevision = regexp.MustCompile(`^[0-9a-f]{12,40}$`)
)

// Accept only the two named RightKit repositories. Never request a URL from a
// lockfile directly. This also excludes credentials, ports and query strings.
func rightKitSwiftURL(source string) (string, bool) {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return "", false
	}
	p := strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), ".git")
	if !strings.EqualFold(p, "/bogusyogi/rightkit") && !strings.EqualFold(p, "/Orthic-Labs/rightkit") {
		return "", false
	}
	return strings.TrimPrefix(p, "/"), true
}

// Tagged Go tools use their module's published versions. A revision first needs resolution at that same proxy.
func (one pin) registryKind() string {
	if one.kind == "cargo-tag" {
		return "swift"
	}
	if one.kind == "tool" && strings.HasPrefix(one.version, "v") && wholeVer.MatchString(one.version[1:]) {
		return "go"
	}
	return one.kind
}

func askRegistry(ctx context.Context, one pin, dates ...bool) (says published) {
	says.withdrawn = map[string]bool{}
	fail := func(why string) published { return published{why: why} }
	var address, accept string
	switch one.registryKind() {
	case "crate":
		if !publicCrate.MatchString(one.name) {
			return fail("invalid crate name")
		}
		address, accept = cratesIndex+one.name[:2]+"/"+one.name[2:4]+"/"+one.name, "*/*"
	case "npm":
		if !publicNPM.MatchString(one.name) {
			return fail("invalid npm name")
		}
		address, accept = npmRegistry+strings.Replace(one.name, "/", "%2f", 1), "application/vnd.npm.install-v1+json"
		if len(dates) > 0 && dates[0] {
			accept = "application/json"
		}
	case "swift":
		repo, ok := rightKitSwiftURL(one.source)
		if !ok {
			return fail("repository is not a canonical RightKit repository")
		}
		address, accept = swiftHost+repo+".git/info/refs?service=git-upload-pack", "*/*"
	case "go":
		if !canonicalGo(one.name) {
			return fail("not a public RightKit module")
		}
		address, accept = goProxy+one.name+"/@latest", "application/json"
	case "tool":
		if !canonicalGo(one.name) || !fullRevision.MatchString(one.version) {
			return fail("not a public RightKit revision")
		}
		address, accept = goProxy+one.name+"/@latest", "application/json"
	default:
		return fail("unknown package source")
	}
	raw, why := registryBody(ctx, address, accept)
	if why != "" {
		return fail(why)
	}
	switch one.registryKind() {
	case "crate":
		for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
			var entry struct {
				Vers   string
				Yanked *bool
			}
			if json.Unmarshal([]byte(line), &entry) != nil || wholeVer.FindStringSubmatch(entry.Vers) == nil || entry.Yanked == nil {
				return fail("invalid crate registry response")
			}
			says.offered = append(says.offered, entry.Vers)
			says.withdrawn[entry.Vers] = *entry.Yanked
		}
		says.complete = true
	case "npm":
		var doc struct {
			Tags     map[string]string `json:"dist-tags"`
			Versions map[string]struct{ Deprecated any }
			Time     map[string]string
		}
		if json.Unmarshal(raw, &doc) != nil || wholeVer.FindStringSubmatch(doc.Tags["latest"]) == nil {
			return fail("invalid npm registry response or latest tag")
		}
		for version, row := range doc.Versions {
			if wholeVer.FindStringSubmatch(version) == nil {
				return fail("invalid npm version")
			}
			says.offered = append(says.offered, version)
			says.withdrawn[version] = row.Deprecated != nil && row.Deprecated != false && row.Deprecated != ""
		}
		says.latest, says.complete = doc.Tags["latest"], true
		says.released, _ = time.Parse(time.RFC3339, doc.Time[says.latest])
		if !slices.Contains(says.offered, says.latest) || says.withdrawn[says.latest] {
			return fail("npm latest tag does not name an available version")
		}
	case "swift":
		says.revisions = tagCommits(raw)
		for _, match := range swiftTag.FindAllStringSubmatch(string(raw), -1) {
			if wholeVer.FindStringSubmatch(match[1]) != nil {
				says.offered = append(says.offered, match[1])
			}
		}
		says.complete = true
	case "go", "tool":
		var doc struct{ Version string }
		if json.Unmarshal(raw, &doc) != nil || !validGoRelease(doc.Version) {
			return fail("invalid Go proxy latest response")
		}
		says.latest, says.offered = doc.Version, []string{doc.Version}
		if one.registryKind() == "tool" {
			// A pinned SHA is not a version. Resolve it at the same module proxy
			// as @latest. An unrelated change on the repository branch cannot
			// supersede a module release.
			info, why := registryBody(ctx, goProxy+one.name+"/@v/"+one.version+".info", accept)
			doc.Version = ""
			if why != "" || json.Unmarshal(info, &doc) != nil || !validGoRelease(doc.Version) {
				return fail("the Go module proxy could not resolve this revision")
			}
			says.resolved = doc.Version
		}
	}
	if len(says.offered) == 0 {
		return fail("registry returned no versions")
	}
	return says
}

func registryBody(ctx context.Context, address, accept string) ([]byte, string) {
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, "invalid registry request"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "gate")
	client := *http.DefaultClient
	client.Timeout = 4 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for attempt := 0; ; attempt++ {
		var retryAfter string
		raw, why, transient := registryAttempt(&client, req, &retryAfter)
		if !transient || attempt >= 2 || stopping.Load() {
			return raw, why
		}
		delay := time.Duration(150<<attempt) * time.Millisecond
		if retryAfter != "" {
			seconds, e := strconv.ParseUint(retryAfter, 10, 31)
			if e == nil {
				delay = max(delay, time.Duration(seconds)*time.Second)
			} else if date, e := http.ParseTime(retryAfter); e == nil {
				delay = max(delay, time.Until(date))
			} else {
				return nil, why
			}
			if delay > 4*time.Second {
				return nil, why
			}
		}
		if ctx.Err() != nil {
			return nil, why
		}
		history.emit("gate.input.observed", time.Now(), M{"input_kind": "registry_retry", "path_id": digestOf(address), "ordinal": attempt + 1, "reason": "transient", "wait_ms": delay.Milliseconds()}, "")
		select {
		case <-ctx.Done():
			return nil, why
		case <-time.After(delay):
		}
	}
}
func registryAttempt(client *http.Client, req *http.Request, retryAfter *string) ([]byte, string, bool) {
	answer, err := client.Do(req)
	if err != nil {
		return nil, "registry did not answer", req.Context().Err() == nil
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		if answer.StatusCode == http.StatusNotFound {
			return nil, "registry entry absent", false
		}
		*retryAfter = answer.Header.Get("Retry-After")
		return nil, "registry did not return a successful response", slices.Contains([]int{408, 429, 500, 502, 503, 504}, answer.StatusCode)
	}
	const limit = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(answer.Body, limit+1))
	if err != nil || len(raw) > limit {
		return nil, "registry response was incomplete or too large", err != nil && req.Context().Err() == nil
	}
	return raw, "", false
}

// Compare numeric identifiers without overflowing machine integers.
func verOrder(a, b string) int {
	x := wholeVer.FindStringSubmatch(strings.TrimPrefix(a, "v"))
	y := wholeVer.FindStringSubmatch(strings.TrimPrefix(b, "v"))
	if x == nil || y == nil {
		return either(x != nil, 1, either(y != nil, -1, 0))
	}
	number := func(a, b string) int {
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	}
	for i := 1; i <= 3; i++ {
		if c := number(x[i], y[i]); c != 0 {
			return c
		}
	}
	if x[4] == "" || y[4] == "" {
		return either(x[4] == y[4], 0, either(x[4] == "", 1, -1))
	}
	p, q := strings.Split(x[4], "."), strings.Split(y[4], ".")
	digits := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	for i := range min(len(p), len(q)) {
		c := strings.Compare(p[i], q[i])
		if digits(p[i]) && digits(q[i]) {
			c = number(p[i], q[i])
		} else if digits(p[i]) != digits(q[i]) {
			c = either(digits(p[i]), -1, 1)
		}
		if c != 0 {
			return c
		}
	}
	return len(p) - len(q)
}

// sameLine is a release-series heuristic. It cannot establish whether an
// app's declared dependency constraints accept an update.
func sameLine(a, b string) bool {
	x := wholeVer.FindStringSubmatch(strings.TrimPrefix(a, "v"))
	y := wholeVer.FindStringSubmatch(strings.TrimPrefix(b, "v"))
	if x == nil || y == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		if x[i] != y[i] {
			return false
		}
		if x[i] != "0" {
			return true
		}
	}
	return true
}

// The npm release driver was removed from RightKit. Its final registry
// version remains downloadable but must never qualify a new consumer.
func (one pin) retired() bool { return one.kind == "npm" && one.name == "@rightkit/release" }

func judgePin(one pin, says published) M {
	row := M{"lock": one.lock, "kind": one.kind, "name": one.name, "locked": one.version, "direct": one.direct}
	// Non-registry specifiers may contain userinfo or a private query string.
	if strings.ContainsAny(one.version, "@?#\r\n") || strings.Contains(one.version, "://") {
		row["locked"] = "[unsupported source]"
	}
	switch {
	case one.retired():
		row["status"], row["reason"] = "retired", "remove @rightkit/release and use RightKit’s Go release tools"
		return row
	case one.source != "" && one.registryKind() != "swift":
		row["status"], row["reason"] = "other-source", "source is outside the public RightKit registry"
		return row
	case one.version == "":
		row["status"], row["reason"] = "not-checked", "no exact version or revision was found"
		return row
	case says.why != "":
		row["status"], row["reason"] = "not-checked", says.why
		return row
	}
	if one.kind == "cargo-tag" && strings.HasPrefix(one.version, "trw-") {
		commits := says.revisions
		says = published{revisions: map[string]string{}, complete: true}
		for tag, rev := range commits {
			if n, ok := strings.CutPrefix(tag, "trw-"); ok && wholeVer.MatchString(n) {
				says.offered = append(says.offered, n)
				says.revisions[n] = rev
			}
		}
		one.version = gitTagNumber(one.version)
		defer func() {
			if latest := str(row, "latest"); latest != "" {
				row["latest"] = "trw-" + latest
			}
		}()
	}
	if one.registryKind() == "swift" {
		one.version = strings.TrimPrefix(one.version, "v")
	}
	if one.registryKind() == "tool" {
		if !validGoRelease(says.resolved) || !validGoRelease(says.latest) {
			row["status"], row["reason"] = "not-checked", "invalid module resolution"
			return row
		}
		row["resolved"], row["basis"] = says.resolved, "Go proxy latest"
		one.version = says.resolved
	}
	if wholeVer.FindStringSubmatch(strings.TrimPrefix(one.version, "v")) == nil {
		row["status"], row["reason"] = "not-checked", "invalid locked version"
		return row
	}
	early := strings.Contains(strings.SplitN(one.version, "+", 2)[0], "-")
	latest := says.latest
	if latest == "" {
		for _, v := range says.offered {
			if says.withdrawn[v] || !early && strings.Contains(strings.SplitN(v, "+", 2)[0], "-") {
				continue
			}
			if verOrder(v, latest) > 0 {
				latest = v
			}
		}
	}
	if latest == "" {
		row["status"], row["reason"] = "not-checked", "no eligible published version"
		return row
	}
	row["latest"] = latest
	if revision := says.revisions[latest]; revision != "" {
		row["latest_revision"] = revision
	}
	switch {
	case says.withdrawn[one.version]:
		row["status"], row["reason"] = "withdrawn", "version was yanked or deprecated"
	case one.registryKind() == "swift" && verOrder(one.version, latest) < 0 && len(says.revisions[latest]) == 40:
		// A superseded tag may no longer be listed. Upgrade only to a release
		// backed by a verified Git object, never accept the old reference.
		row["status"], row["different_series"] = "behind", !sameLine(one.version, latest)
	case says.complete && !slices.Contains(says.offered, one.version):
		row["status"], row["reason"] = "not-checked", "locked version is absent from the registry response"
	case verOrder(one.version, latest) < 0:
		row["status"], row["different_series"] = "behind", !sameLine(one.version, latest)
	case verOrder(one.version, latest) > 0:
		row["status"], row["reason"] = "different", "locked version is ahead of the selected public release"
	case (path.Base(one.lock) == "Package.resolved" || one.kind == "cargo-tag" && path.Base(one.lock) == "Cargo.lock") &&
		(len(one.revision) != 40 || one.revision != says.revisions[latest]):
		row["status"], row["reason"] = "not-checked", "locked revision does not match the published tag"
	default:
		row["status"] = "current"
	}
	return row
}
