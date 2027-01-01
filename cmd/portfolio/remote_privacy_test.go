package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPortfolioScanOnlyEnrichesVerifiedGitHubCheckout(t *testing.T) {
	hasGitE2E(t)
	ws := t.TempDir()
	makeFixtureGitRepo(t, ws, "https://github.com/AcmeLab/reports.git")
	for _, tc := range []struct {
		dir, origin, push string
	}{
		{"real", "https://user:INVENTED_TOKEN@github.com/AcmeLab/shared-component.git", ""},
		{"foreign", "https://example.invalid/AcmeLab/shared-component.git", ""},
		{"query", "https://github.com/AcmeLab/query-component.git?token=INVENTED_TOKEN", ""},
		{"conflict", "https://github.com/AcmeLab/conflict-component.git", "https://example.invalid/AcmeLab/conflict-component.git"},
		{"local", "", ""},
	} {
		dir := filepath.Join(ws, tc.dir)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		makeFixtureGitRepo(t, dir, tc.origin)
		if tc.push != "" {
			if out, err := exec.Command("git", "-C", dir, "config", "remote.origin.pushurl", tc.push).CombinedOutput(); err != nil {
				t.Fatalf("synthetic push fixture: %v %s", err, out)
			}
		}
	}
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	t.Setenv("PORTFOLIO_TEST_GH_CALLS", calls)
	t.Setenv("GH_HOST", "example.invalid")
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(`#!/bin/sh
printf '%s\n' "$*" >> "$PORTFOLIO_TEST_GH_CALLS"
case "$*" in
  "repo view github.com/acmelab/reports --json nameWithOwner,visibility")
    printf '{"nameWithOwner":"AcmeLab/reports","visibility":"PRIVATE"}';;
  "pr list --repo github.com/AcmeLab/shared-component --state open --json number")
    printf '[{"number":1}]';;
  "issue list --repo github.com/AcmeLab/shared-component --state open --json number")
    printf '[]';;
  "release view --repo github.com/AcmeLab/shared-component --json tagName,isPrerelease")
    printf '{"tagName":"v1.0.0","isPrerelease":false}';;
  *) echo INVENTED_TOKEN >&2; exit 1;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out, diag bytes.Buffer
	if code := dispatch([]string{"--wfctl-cli", "portfolio", "scan", ws}, &out, &diag); code != 0 {
		t.Fatalf("scan failed: %d %s", code, diag.String())
	}
	body, err := os.ReadFile(filepath.Join(ws, "docs", "PORTFOLIO.md"))
	if err != nil {
		t.Fatal(err)
	}
	logged, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	all := string(body) + out.String() + diag.String() + string(logged)
	if strings.Contains(all, "INVENTED_TOKEN") || strings.Contains(all, "example.invalid") {
		t.Fatal("raw remote or diagnostic was disclosed")
	}
	if strings.Count(string(logged), "\n") != 4 ||
		strings.Count(string(body), "## AcmeLab/shared-component\n") != 1 ||
		strings.Count(string(body), "## local://") != 4 ||
		!strings.Contains(string(body), "- latest-release: v1.0.0") ||
		!strings.Contains(string(body), "- remote: https://github.com/AcmeLab/shared-component") {
		t.Fatalf("provider-qualified enrichment or local classification not exact: %s", logged)
	}
}
