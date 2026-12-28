package main

import "testing"

// Local configuration names the provider authority. A mirror's directory
// spelling must not turn it into a GitHub origin or start any provider work.
func TestCIOriginMustNameGitHubAuthority(t *testing.T) {
	for _, tc := range []struct{ origin, slug string }{
		{"https://github.com/Example/Repo.git", "Example/Repo"},
		{"https://github.com/Example/Repo/", "Example/Repo"},
		{"git@github.com:Example/Repo.git", "Example/Repo"},
		{"ssh://git@github.com/Example/Repo.git", "Example/Repo"},
		{"https://mirror.invalid/services/github.com/Example/Repo.git", ""},
		{"https://mirror.github.com/Example/Repo.git", ""},
		{"github.com/Example/Repo.git", ""}, // a relative local path
	} {
		t.Run(tc.origin, func(t *testing.T) {
			match := githubSlug.FindStringSubmatch(tc.origin)
			got := ""
			if match != nil {
				got = match[1]
			}
			if got != tc.slug {
				t.Errorf("origin admission = %q, want %q", got, tc.slug)
			}
		})
	}
}
