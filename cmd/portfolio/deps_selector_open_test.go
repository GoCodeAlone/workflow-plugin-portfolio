//go:build (linux && !android) || (darwin && !ios)

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Exercise the production helper immediately after Lstat, without a timing
// race or a process-wide hook. A child blocked on FIFO open must be reaped.
func TestSelectorPostLstatOpen(t *testing.T) {
	const childCase = "PORTFOLIO_SELECTOR_CHILD"
	const receipt = "selector-check-complete "
	if scenario := os.Getenv(childCase); scenario != "" {
		checkSelectorReplacement(t, scenario)
		fmt.Println(receipt + scenario)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal("cannot locate test executable")
	}
	for _, scenario := range []string{"regular", "fifo", "same_inode_symlink", "different_regular", "limit", "limit_plus_one"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, self, "-test.run=^TestSelectorPostLstatOpen$")
			cmd.Dir = dir
			cmd.Env = []string{childCase + "=" + scenario, "TMPDIR=" + dir, "HOME=" + dir, "PATH=" + dir, "GORACE=atexit_sleep_ms=0"}
			cmd.WaitDelay = time.Second
			out, err := cmd.Output()
			if ctx.Err() != nil {
				t.Fatal("selector helper exceeded watchdog")
			}
			if err != nil || bytes.Count(out, []byte(receipt+scenario+"\n")) != 1 {
				t.Fatal("selector helper failed or did not confirm this case")
			}
		})
	}
}

func checkSelectorReplacement(t *testing.T, scenario string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "selector")
	// A valid empty array reaches target_count only if the entire file is
	// admitted. Padding to the limit tests truncation independently of JSON.
	data := "[]"
	if scenario == "limit" || scenario == "limit_plus_one" {
		data += strings.Repeat(" ", (64<<10)-len(data))
	}
	if os.WriteFile(path, []byte(data), 0600) != nil {
		t.Fatal("selector setup failed")
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() != int64(len(data)) {
		t.Fatal("unexpected initial selector")
	}
	want := invalidSelector
	switch scenario {
	case "regular", "limit":
		want = "target_count"
	case "limit_plus_one":
		if os.WriteFile(path, []byte(data+" "), 0600) != nil {
			t.Fatal("selector growth failed")
		}
	case "fifo", "same_inode_symlink", "different_regular":
		// Keep the original inode alive. Following this symlink would pass
		// SameFile, and opening the FIFO without O_NONBLOCK waits for a writer.
		original := path + ".original"
		if os.Rename(path, original) != nil {
			t.Fatal("selector move failed")
		}
		switch scenario {
		case "fifo":
			err = syscall.Mkfifo(path, 0600)
		case "same_inode_symlink":
			err = os.Symlink(original, path)
		case "different_regular":
			err = os.WriteFile(path, []byte(data), 0600)
		}
		if err != nil {
			t.Fatal("selector replacement failed")
		}
	default:
		t.Fatal("unknown selector control")
	}
	if checkTargetFileAfterLstat(path, before) != want {
		t.Fatal("unexpected selector decision")
	}
}
