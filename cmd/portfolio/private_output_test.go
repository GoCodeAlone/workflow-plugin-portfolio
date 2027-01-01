package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanPrivateOutputOwner(t *testing.T) {
	hasGitE2E(t)
	fakeBin := t.TempDir()
	gh := filepath.Join(fakeBin, "gh")
	if err := os.WriteFile(gh, []byte(`#!/bin/sh
case "$*" in
  "repo view github.com/GoCodeAlone/workspace --json nameWithOwner,visibility")
    printf '{"nameWithOwner":"GoCodeAlone/workspace","visibility":"PRIVATE"}';;
  "repo view github.com/acmelab/private-reports --json nameWithOwner,visibility")
    printf '{"nameWithOwner":"AcmeLab/private-reports","visibility":"PRIVATE"}';;
  "repo view github.com/otherorg/public-reports --json nameWithOwner,visibility")
    printf '{"nameWithOwner":"OtherOrg/public-reports","visibility":"PUBLIC"}';;
  "api graphql --hostname github.com "*)
    case "$*" in
      *"org=acmelab") printf '{"data":{"organization":{"login":"AcmeLab","repositories":{"totalCount":0,"pageInfo":{"hasNextPage":false},"nodes":[]}}}}';;
      *) exit 1;;
    esac;;
  *) exit 1;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name    string
		origin  string
		push    string
		symlink bool
		want    int
	}{
		{"second private org", "https://github.com/AcmeLab/private-reports.git", "", false, 0},
		{"unrelated public despite private default", "https://github.com/OtherOrg/public-reports.git", "", false, 3},
		{"wrong provider", "https://example.invalid/AcmeLab/private-reports.git", "", false, 3},
		{"foreign push", "https://github.com/AcmeLab/private-reports.git", "https://github.com/OtherOrg/public-reports.git", false, 3},
		{"symlink output ancestor", "https://github.com/AcmeLab/private-reports.git", "", true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			makeFixtureGitRepo(t, ws, tc.origin)
			if tc.push != "" {
				if out, err := exec.Command("git", "-C", ws, "config", "remote.origin.pushurl", tc.push).CombinedOutput(); err != nil {
					t.Fatalf("configure synthetic push: %v: %s", err, out)
				}
			}
			target := filepath.Join(ws, "docs")
			if tc.symlink {
				target = t.TempDir()
				if err := os.Symlink(target, filepath.Join(ws, "docs")); err != nil {
					t.Fatal(err)
				}
			}
			var out, diag bytes.Buffer
			code := dispatch([]string{"--wfctl-cli", "portfolio", "scan", ws}, &out, &diag)
			if code != tc.want {
				t.Fatalf("code %d want %d: %s", code, tc.want, diag.String())
			}
			for _, name := range []string{"PORTFOLIO.md", "FOLLOWUPS.md", "PROJECTS.md"} {
				_, err := os.Stat(filepath.Join(target, name))
				if tc.want != 0 || name == "PROJECTS.md" {
					if !os.IsNotExist(err) {
						t.Fatalf("unauthorized or opt-in output %s: %v", name, err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "second private org" {
				out.Reset()
				diag.Reset()
				if code := dispatch([]string{"--wfctl-cli", "portfolio", "deps", "scan", ws}, &out, &diag); code != 0 {
					t.Fatalf("dependency scan: %d: %s", code, diag.String())
				}
				data, err := os.ReadFile(filepath.Join(ws, "docs", "DEPENDENCIES.json"))
				if err != nil || !strings.Contains(string(data), `"organization": "AcmeLab"`) {
					t.Fatalf("dependency census used wrong organization: %v: %s", err, data)
				}
			}
		})
	}
}

func TestReadOnlyDepsDoesNotAssumeDefaultOrganization(t *testing.T) {
	hasGitE2E(t)
	ws := t.TempDir()
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	t.Setenv("PORTFOLIO_TEST_GH_CALLS", log)
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$PORTFOLIO_TEST_GH_CALLS\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out, diag bytes.Buffer
	if code := dispatch([]string{"--wfctl-cli", "portfolio", "deps", "reverse", ws, "example.invalid/library"}, &out, &diag); code != 0 {
		t.Fatalf("read-only local query failed: %s", diag.String())
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("unknown local root must not query ambient org: %v", err)
	}
	if !strings.Contains(out.String(), "organization census unknown") {
		t.Fatal("no census must remain unknown")
	}
}
