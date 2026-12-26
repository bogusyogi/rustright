//go:build windows

package main

import (
	"errors"
	"strings"
	"testing"
)

// TestP102WindowsLinkRefusalNamesTheRight: a link in a stored output that Windows refuses says what it needs: Developer Mode or the right to make
// links, and not only Windows' raw words (P102, 26 December 2026).
func TestP102WindowsLinkRefusalNamesTheRight(t *testing.T) {
	err := windowsLinkErrB(errors.New("A required privilege is not held by the client."))
	if err == nil || !strings.Contains(err.Error(), "Developer Mode") {
		t.Errorf("a refused link says %v: want the right it needs named", err)
	}
}
