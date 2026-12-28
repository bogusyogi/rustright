package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// published records only what the public source actually returned. Go's
// latest endpoint and Git's HEAD do not enumerate all historical versions.
type published struct {
	offered   []string
	withdrawn map[string]bool
	latest    string
	complete  bool
	why       string
}

var (
	publicCrate  = regexp.MustCompile("^rightkit(-[a-z0-9_-]+)?$")
	publicNPM    = regexp.MustCompile("^@rightkit/[a-z0-9][a-z0-9._-]*$")
	goProxy      = "https://proxy.golang.org/"
	publicModule = regexp.MustCompile(`^github\.com/bogusyogi/rightkit(?:/[a-z0-9][a-z0-9._/-]*)?$`)
	gitHead      = regexp.MustCompile("([0-9a-f]{40}) HEAD\x00")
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

// Tagged Go tools use their module's published versions. Only a commit
// pin should be compared with the Git repository's default branch.
func (one pin) registryKind() string {
	if one.kind == "tool" && strings.HasPrefix(one.version, "v") && wholeVer.MatchString(one.version[1:]) {
		return "go"
	}
	return one.kind
}

func askRegistry(ctx context.Context, one pin) (says published) {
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
		address, accept = swiftHost+"bogusyogi/rightkit.git/info/refs?service=git-upload-pack", "*/*"
	default:
		return fail("unknown package source")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return fail("invalid registry request")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "gate")
	client := *http.DefaultClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	answer, err := client.Do(req)
	if err != nil {
		return fail("registry did not answer")
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return fail("registry did not return a successful response")
	}
	const limit = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(answer.Body, limit+1))
	if err != nil || len(raw) > limit {
		return fail("registry response was incomplete or too large")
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
		if !slices.Contains(says.offered, says.latest) || says.withdrawn[says.latest] {
			return fail("npm latest tag does not name an available version")
		}
	case "swift":
		for _, match := range swiftTag.FindAllStringSubmatch(string(raw), -1) {
			if wholeVer.FindStringSubmatch(match[1]) != nil {
				says.offered = append(says.offered, match[1])
			}
		}
		says.complete = true
	case "go":
		var doc struct{ Version string }
		if json.Unmarshal(raw, &doc) != nil || wholeVer.FindStringSubmatch(strings.TrimPrefix(doc.Version, "v")) == nil {
			return fail("invalid Go proxy latest response")
		}
		says.latest = doc.Version
		says.offered = []string{doc.Version}
	case "tool":
		m := gitHead.FindSubmatch(raw)
		if len(m) != 2 {
			return fail("public repository HEAD was not returned")
		}
		says.latest = string(m[1])
		says.offered = []string{says.latest}
	}
	if len(says.offered) == 0 {
		return fail("registry returned no versions")
	}
	return says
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

func judgePin(one pin, says published) M {
	row := M{"lock": one.lock, "kind": one.kind, "name": one.name, "locked": one.version, "direct": one.direct}
	switch {
	case one.source != "" && one.kind != "swift":
		row["status"], row["reason"] = "other-source", "source is outside the public RightKit registry"
		return row
	case one.version == "":
		row["status"], row["reason"] = "not-checked", "no exact version or revision was found"
		return row
	case says.why != "":
		row["status"], row["reason"] = "not-checked", says.why
		return row
	}
	if one.registryKind() == "tool" {
		if len(says.latest) != 40 || !fullRevision.MatchString(one.version) {
			row["status"], row["reason"] = "not-checked", "invalid revision"
			return row
		}
		row["latest"], row["basis"] = says.latest, "public default branch HEAD"
		if strings.HasPrefix(says.latest, one.version) {
			row["status"] = "current"
		} else {
			row["status"], row["reason"] = "different", "revision differs from public default branch HEAD"
		}
		return row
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
	switch {
	case says.withdrawn[one.version]:
		row["status"], row["reason"] = "withdrawn", "version was yanked or deprecated"
	case says.complete && !slices.Contains(says.offered, one.version):
		row["status"], row["reason"] = "not-checked", "locked version is absent from the registry response"
	case verOrder(one.version, latest) < 0:
		row["status"], row["different_series"] = "behind", !sameLine(one.version, latest)
	case verOrder(one.version, latest) > 0:
		row["status"], row["reason"] = "different", "locked version is ahead of the selected public release"
	default:
		row["status"] = "current"
	}
	return row
}
