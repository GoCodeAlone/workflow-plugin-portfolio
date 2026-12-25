package visibility

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// skipIfNoGH skips the test when the gh CLI binary is unavailable. These
// tests exercise real gh subprocesses (no mocks) so the visibility JSON
// contract (`{"visibility":"PRIVATE"|"PUBLIC"}`) and the fail-closed path
// are validated against the actual binary.
func skipIfNoGH(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("gh"); err != nil {
		t.Skip("gh binary not available; skipping real-gh visibility test")
	}
}

// TestAssertTargetPrivatePublicRepoReturnsError proves V7 fail-closed: a
// PUBLIC repo aborts the write (returns a non-nil error). GoCodeAlone/workflow
// is PUBLIC, so it serves as a reliable non-private target.
func TestAssertTargetPrivatePublicRepoReturnsError(t *testing.T) {
	skipIfNoGH(t)
	err := AssertTargetPrivate(context.Background(), "GoCodeAlone/workflow")
	if err == nil {
		t.Fatal("expected error for PUBLIC repo, got nil (V7 fail-closed violated)")
	}
}

// TestAssertTargetPrivateUnknownRepoReturnsError proves an unknown repo also
// fails closed (never proceeds to write on gh error).
func TestAssertTargetPrivateUnknownRepoReturnsError(t *testing.T) {
	skipIfNoGH(t)
	err := AssertTargetPrivate(context.Background(), "GoCodeAlone/__nope_xyz_repo_123__")
	if err == nil {
		t.Fatal("expected error for unknown repo, got nil (V7 fail-closed violated)")
	}
}

// TestAssertTargetPrivateEmptyTargetReturnsError proves an empty target is
// rejected before invoking gh.
func TestAssertTargetPrivateEmptyTargetReturnsError(t *testing.T) {
	if err := AssertTargetPrivate(context.Background(), ""); err == nil {
		t.Fatal("expected error for empty target, got nil")
	}
}

func TestAssertTargetPrivateExplicitGitHubHostAndIdentity(t *testing.T) {
	bin := t.TempDir()
	// Alternate enterprise host reports PRIVATE for the same owner/name.
	// Explicit github.com host reports the actual PUBLIC repo.
	script := `#!/bin/sh
if [ "$1" = repo ] && [ "$2" = view ]; then
case "$3" in
github.com/GoCodeAlone/public) printf '%s\n' '{"visibility":"PUBLIC","nameWithOwner":"GoCodeAlone/public"}';;
github.com/GoCodeAlone/private) printf '%s\n' '{"visibility":"PRIVATE","nameWithOwner":"GoCodeAlone/private"}';;
github.com/GoCodeAlone/mismatch) printf '%s\n' '{"visibility":"PRIVATE","nameWithOwner":"GoCodeAlone/other"}';;
*) printf '%s\n' '{"visibility":"PRIVATE","nameWithOwner":"GoCodeAlone/private"}';;
esac
else exit 1
fi
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH_HOST", "enterprise.example.invalid")
	for _, tc := range []struct {
		repo    string
		private bool
	}{
		{"GoCodeAlone/public", false},
		{"GoCodeAlone/private", true},
		{"GoCodeAlone/mismatch", false},
	} {
		t.Run(tc.repo, func(t *testing.T) {
			err := AssertTargetPrivate(t.Context(), tc.repo)
			if (err == nil) != tc.private {
				t.Errorf("visibility of exact github.com target: %v", err)
			}
		})
	}
}
