//go:build (!linux && !darwin) || android || ios

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSelectorOpenUnsupported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "selector")
	if os.WriteFile(path, []byte("[]"), 0600) != nil {
		t.Fatal("selector setup failed")
	}
	if checkTargetFile(path) != invalidSelector {
		t.Fatal("unsupported platform reached selector parsing")
	}
}
