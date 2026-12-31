package discover

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" || os.Getenv("GITHUB_REPOSITORY") != "bogusyogi/rustright" {
		fmt.Fprintln(os.Stderr, "Gate discovery tests require hosted CI. Use gate remote")
		os.Exit(2)
	}
	os.Exit(m.Run())
}
