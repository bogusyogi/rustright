package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestALimitIsToldFromARefusal(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	answer := func(status, headers, message string) string {
		return "HTTP/2.0 " + status + "\r\n" + headers + "\r\n" + `{"message":"` + message + `"}` + "gh: said\n"
	}
	spent := func(in time.Duration) string {
		return fmt.Sprintf("X-Ratelimit-Remaining: 0\r\nX-Ratelimit-Reset: %d\r\n", now.Add(in).Unix())
	}
	for name, c := range map[string]struct {
		answer string
		wait   time.Duration
		is     bool
	}{
		"Retry-After":                      {answer("429 Too Many Requests", "Retry-After: 42\r\n", "slow down"), 42 * time.Second, true},
		"Retry-After before the reset":     {answer("403 Forbidden", "Retry-After: 42\r\n"+spent(time.Hour), "You have exceeded a secondary rate limit"), 42 * time.Second, true},
		"the reset":                        {answer("403 Forbidden", spent(10*time.Minute), "API rate limit exceeded for user ID 1."), 10*time.Minute + time.Second, true},
		"a reset that is over":             {answer("403 Forbidden", spent(-time.Minute), "API rate limit exceeded for user ID 1."), time.Second, true},
		"a secondary limit without a time": {answer("403 Forbidden", "X-Ratelimit-Remaining: 3000\r\nX-Ratelimit-Reset: 1800003600\r\n", "You have exceeded a secondary rate limit"), time.Minute, true},
		"429 without a word":               {answer("429 Too Many Requests", "", ""), time.Minute, true},
		"a proxy that speaks 1.1":          {strings.Replace(answer("429 Too Many Requests", "Retry-After: 7\r\n", ""), "HTTP/2.0", "HTTP/1.1", 1), 7 * time.Second, true},
		"no right, over 1.1":               {strings.Replace(answer("403 Forbidden", "", "Resource not accessible"), "HTTP/2.0", "HTTP/1.1", 1), 0, false},
		"signed out, over 1.1":             {strings.Replace(answer("401 Unauthorized", "", "Bad credentials: rate limit"), "HTTP/2.0", "HTTP/1.1", 1), 0, false},
		"a status inside the body":         {"HTTP/2.0 500 Internal Server Error\r\n\r\nHTTP/1.1 429 Too Many Requests\r\nRetry-After: 9", 0, false},
		"no right":                         {answer("403 Forbidden", "X-Ratelimit-Remaining: 3000\r\n", "Resource not accessible by personal access token"), 0, false},
		"no right, on the last request":    {answer("403 Forbidden", spent(time.Hour), "Resource not accessible by personal access token"), 0, false},
		"signed out":                       {answer("401 Unauthorized", "", "Bad credentials"), 0, false},
		"a repository named rate limit":    {answer("404 Not Found", "", "no such repository: rate limit"), 0, false},
		"a success that speaks of limits":  {"HTTP/2.0 200 OK\r\nRetry-After: 9\r\n\r\nin_progress rate limit", 0, false},
		"gh that did not reach GitHub":     {"error connecting to api.github.com", 0, false},
		"a header only the body speaks of": {answer("403 Forbidden", "", "Retry-After: 5"), 0, false},
	} {
		if wait, is := limitedAnswer(c.answer, now, 0); wait != c.wait || is != c.is {
			t.Errorf("%s: %v %v, want %v %v", name, wait, is, c.wait, c.is)
		}
	}
	for again, want := range map[int]time.Duration{1: 2 * time.Minute, 3: 8 * time.Minute, 4: 15 * time.Minute, 99: 15 * time.Minute} {
		if wait, is := limitedAnswer(answer("429 Too Many Requests", "", ""), now, again); wait != want || !is {
			t.Errorf("no time was named %d times before: %v, want %v", again, wait, want)
		}
	}
}

// The shape is that of `gh api -i` as seen on 25 December 2026: a status line without a return, headers with one, and gh's own line behind the body.
// The 404 and the text of the spent limit were seen; the headers of the 401 and 403 are those GitHub documents.
func TestALimitInAnswersAsGhPrintsThem(t *testing.T) {
	const common = "Access-Control-Allow-Origin: *\r\nContent-Type: application/json; charset=utf-8\r\nDate: Fri, 25 Dec 2026 09:48:33 GMT\r\nServer: github.com\r\nX-Github-Request-Id: 71DD:51DAF\r\n"
	now := time.Date(2026, 12, 25, 9, 48, 33, 0, time.UTC)
	for _, proto := range []string{"HTTP/2.0", "HTTP/1.1"} {
		for name, c := range map[string]struct {
			answer string
			wait   time.Duration
			is     bool
		}{
			"spent": {" 403 Forbidden\n" + common + "X-Ratelimit-Limit: 5000\r\nX-Ratelimit-Remaining: 0\r\nX-Ratelimit-Reset: 1798192920\r\nX-Ratelimit-Resource: core\r\nX-Ratelimit-Used: 5000\r\n\r\n" +
				`{"message":"API rate limit exceeded for user ID 1. If you reach out to GitHub Support for help, please include the request ID","documentation_url":"https://docs.github.com/","status":"403"}` +
				"gh: API rate limit exceeded for user ID 1. (HTTP 403)", 808 * time.Second, true},
			"not found": {" 404 Not Found\n" + common + "X-Ratelimit-Remaining: 3586\r\nX-Ratelimit-Reset: 1798196115\r\n\r\n" + `{"message":"Not Found","status":"404"}gh: Not Found (HTTP 404)`, 0, false},
			"no right": {" 403 Forbidden\n" + common + "X-Accepted-Github-Permissions: actions=read\r\nX-Ratelimit-Remaining: 3585\r\nX-Ratelimit-Reset: 1798196115\r\n\r\n" +
				`{"message":"Resource not accessible by personal access token","status":"403"}gh: Resource not accessible by personal access token (HTTP 403)`, 0, false},
			"signed out": {" 401 Unauthorized\n" + common + "X-Ratelimit-Limit: 60\r\nX-Ratelimit-Remaining: 0\r\nX-Ratelimit-Reset: 1798192920\r\n\r\n" + `{"message":"Bad credentials","status":"401"}gh: Bad credentials (HTTP 401)`, 0, false},
		} {
			if wait, is := limitedAnswer(proto+c.answer, now, 0); wait != c.wait || is != c.is {
				t.Errorf("%s, %s: %v %v, want %v %v", proto, name, wait, is, c.wait, c.is)
			}
		}
	}
}

func limitedAnswer(answer string, now time.Time, again int) (time.Duration, bool) {
	head, body, _ := strings.Cut(strings.ReplaceAll(answer, "\r\n", "\n"), "\n\n")
	return limited(head, body, now, again)
}
