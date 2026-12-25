package main

import (
	"fmt"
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
		"no right":                         {answer("403 Forbidden", "X-Ratelimit-Remaining: 3000\r\n", "Resource not accessible by personal access token"), 0, false},
		"no right, on the last request":    {answer("403 Forbidden", spent(time.Hour), "Resource not accessible by personal access token"), 0, false},
		"signed out":                       {answer("401 Unauthorized", "", "Bad credentials"), 0, false},
		"a repository named rate limit":    {answer("404 Not Found", "", "no such repository: rate limit"), 0, false},
		"a success that speaks of limits":  {"HTTP/2.0 200 OK\r\nRetry-After: 9\r\n\r\nin_progress rate limit", 0, false},
		"gh that did not reach GitHub":     {"error connecting to api.github.com", 0, false},
		"a header only the body speaks of": {answer("403 Forbidden", "", "Retry-After: 5"), 0, false},
	} {
		if wait, is := limited(c.answer, now, 0); wait != c.wait || is != c.is {
			t.Errorf("%s: %v %v, want %v %v", name, wait, is, c.wait, c.is)
		}
	}
	for again, want := range map[int]time.Duration{1: 2 * time.Minute, 3: 8 * time.Minute, 4: 15 * time.Minute, 99: 15 * time.Minute} {
		if wait, is := limited(answer("429 Too Many Requests", "", ""), now, again); wait != want || !is {
			t.Errorf("no time was named %d times before: %v, want %v", again, wait, want)
		}
	}
}
