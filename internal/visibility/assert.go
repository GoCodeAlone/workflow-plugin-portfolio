// Package visibility enforces pre-write safety invariants on the portfolio
// catalog generator. The headline guard (V7): the workspace repo is PRIVATE,
// and the scanner MUST fail closed (abort the write) if that cannot be
// confirmed — never proceed to overwrite docs on an assumed-private repo.
package visibility

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// ErrNotPrivate is returned by AssertTargetPrivate when the target repo is
// confirmed PUBLIC (or its visibility cannot be verified). Callers MUST
// treat this as fail-closed: abort the write.
var ErrNotPrivate = errors.New("target repo is not confirmed PRIVATE")

// DefaultTargetRepo is the canonical workspace repo asserted by the portfolio
// scanner when no explicit target is supplied. Parameterized in
// AssertTargetPrivate for testability.
const DefaultTargetRepo = "GoCodeAlone/workspace"

var repoTargetPattern = regexp.MustCompile(`^[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+$`)

// AssertTargetPrivate verifies (V7) that the target repo is PRIVATE via
// `gh repo view github.com/<repo> --json nameWithOwner,visibility`. It returns nil
// only when gh confirms the exact repository identity and visibility == "PRIVATE".
// Any other outcome — PUBLIC, unknown,
// gh missing/unauthenticated/offline, repo not found, or empty target —
// returns a non-nil error wrapping ErrNotPrivate (fail closed: never
// proceed to write).
//
// The repo target is a parameter so tests can point at a known-PUBLIC repo
// (GoCodeAlone/workflow) to exercise the negative path. Callers MUST supply
// a concrete target; an empty string is rejected (fail closed) rather than
// silently substituting the default — the caller is responsible for passing
// DefaultTargetRepo when it wants the canonical workspace assertion.
func AssertTargetPrivate(ctx context.Context, repo string) error {
	target := strings.TrimSpace(repo)
	if !repoTargetPattern.MatchString(target) {
		return fmt.Errorf("%w: target must be a concrete GitHub owner/repository", ErrNotPrivate)
	}

	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("%w: gh binary not found in PATH, cannot verify %q is private (%v)", ErrNotPrivate, target, err)
	}

	// Bound the gh invocation by the caller's context deadline (if any).
	cmd := exec.CommandContext(ctx, "gh", "repo", "view", "github.com/"+target, "--json", "nameWithOwner,visibility")
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("%w: gh repo view %q failed: %v", ErrNotPrivate, target, err)
	}

	var view struct {
		Visibility    string `json:"visibility"`
		NameWithOwner string `json:"nameWithOwner"`
	}
	if jErr := json.Unmarshal(out, &view); jErr != nil {
		return fmt.Errorf("%w: gh repo view %q returned unparseable JSON: %v", ErrNotPrivate, target, jErr)
	}

	if !strings.EqualFold(view.NameWithOwner, target) || view.Visibility != "PRIVATE" {
		return fmt.Errorf("%w: %q identity or visibility not confirmed", ErrNotPrivate, target)
	}
	return nil
}
