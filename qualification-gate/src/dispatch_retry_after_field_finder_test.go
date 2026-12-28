package main

import (
	"net/http"
	"testing"
	"time"
)

// RFC 9110 §10.2.3 permits a delay or HTTP-date; field OWS can contain HTAB.
func TestCIWatchHonorsRetryAfterField(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	for _, tc := range []struct {
		name, status, header string
		want                 time.Duration
		rateLimited          bool
	}{
		{"numeric control", "429 Too Many Requests", "Retry-After: 120", 120 * time.Second, true},
		{"numeric with horizontal whitespace", "429 Too Many Requests", "Retry-After:\t120\t", 120 * time.Second, true},
		{"HTTP-date", "429 Too Many Requests", "Retry-After: " + now.Add(120*time.Second).Format(http.TimeFormat), 120 * time.Second, true},
		{"permission denial without timing field", "403 Forbidden", "X-Ratelimit-Remaining: 100", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message := "wait before polling again"
			if !tc.rateLimited {
				message = "resource not accessible"
			}
			raw := "HTTP/1.1 " + tc.status + "\r\n" + tc.header + "\r\n\r\n" + message
			delay, limited := limitedAnswer(raw, now, 0)
			if delay != tc.want || limited != tc.rateLimited {
				t.Fatalf("watch delay = %v, rate limited = %v; want %v, %v", delay, limited, tc.want, tc.rateLimited)
			}
		})
	}
}
