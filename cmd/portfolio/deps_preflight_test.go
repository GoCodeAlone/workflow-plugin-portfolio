//go:build (linux && !android) || (darwin && !ios)

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// An approved label is caller input. Even the complete, well-formed private
// selector must stop before checkout resolution, census or output handling.
func TestDepsScanBoundedRefusal(t *testing.T) {
	const sha = "1234567890123456789012345678901234567890"
	row := func(n int) string {
		return fmt.Sprintf(`{"repo":"synthetic/target%[1]d","repository_id":%[1]d,"source_ref":"refs/heads/main","source_sha":"%[2]s","tree":"%[2]s","visibility":"PRIVATE","checkout":"target%[1]d","guard":"approved"}`, n, sha)
	}
	batch := func(rows ...string) string { return "[" + strings.Join(rows, ",") + "]" }
	valid := batch(row(1), row(2), row(3))
	denied := strings.Replace(row(1), "approved", "denied", 1)
	public := strings.Replace(row(3), "PRIVATE", "PUBLIC", 1)
	replace := func(from, to string) string { return strings.Replace(valid, from, to, 1) }
	const selector = "selector-marker.json"
	const workspace = "workspace-marker"
	const receipt = "batch/receipt.json"
	const outputs = "--out-json=batch/result.json --out-md=batch/result.md"
	const full = "--targets " + selector + " --out-receipt " + receipt + " " + outputs + " " + workspace
	const local = "--targets " + selector + " --out-receipt " + receipt + " " + outputs + " ."
	const trailing = workspace + " " + outputs + " --out-receipt=" + receipt + " --targets=" + selector
	const invalid = "invalid_arguments"
	const authority = "read_authority_required"
	for _, tc := range []struct {
		name, args, input string
		exit              int
		reason            string
	}{
		{"selector_first", full, valid, 3, authority},
		{"selector_last_equals", trailing, valid, 3, authority},
		{"receipt_first", "--out-receipt " + receipt + " " + workspace + " --targets=" + selector + " --out-json batch/result.json --out-md batch/result.md", valid, 3, authority},
		{"no_selector", workspace + " --out-receipt " + receipt + " " + outputs, valid, 2, invalid},
		{"no_receipt", workspace + " --targets=" + selector + " " + outputs, valid, 2, invalid},
		{"missing_value", workspace + " --targets", valid, 2, invalid},
		{"missing_receipt_value", workspace + " --out-receipt", valid, 2, invalid},
		{"help_as_selector_value", "--targets --help", valid, 2, invalid},
		{"help_before_receipt", "-h --out-receipt=" + receipt + " " + workspace, valid, 2, invalid},
		{"empty_value", strings.Replace(trailing, "--targets="+selector, "--targets=", 1), valid, 2, invalid},
		{"swallowed_targets", workspace + " --out-md --targets " + selector, valid, 2, invalid},
		{"swallowed_receipt", workspace + " --out-json --out-receipt=" + receipt, valid, 2, invalid},
		{"duplicate_option", full + " --targets=" + selector, valid, 2, invalid},
		{"duplicate_receipt", full + " --out-receipt=" + receipt, valid, 2, invalid},
		{"no_workspace", strings.TrimSuffix(full, " "+workspace), valid, 2, invalid},
		{"extra_argument", full + " extra", valid, 2, invalid},
		{"missing_outputs", strings.Replace(full, outputs, "", 1), valid, 2, invalid},
		{"alias", strings.Replace(full, receipt, "batch/./result.json", 1), valid, 2, invalid},
		{"selector_inside_workspace", local, valid, 3, authority},
		{"selector_as_output", strings.Replace(local, receipt, "./"+selector, 1), valid, 2, invalid},
		{"workspace_as_output", strings.Replace(full, receipt, ".", 1), valid, 2, invalid},
		{"outside_workspace", strings.Replace(full, receipt, "../receipt.json", 1), valid, 2, invalid},
		{"missing_file", full, valid, 2, "invalid_selector"},
		{"directory", full, valid, 2, "invalid_selector"},
		{"symlink", full, valid, 2, "invalid_selector"},
		{"too_large", full, valid + strings.Repeat(" ", 65536), 2, "invalid_selector"},
		{"malformed", full, "{private-marker", 2, "invalid_selector"},
		{"trailing_json", full, valid + " null", 2, "invalid_selector"},
		{"duplicate_key", full, replace(`"guard"`, `"gu\u0061rd":"denied","guard"`), 2, "invalid_selector"},
		{"unexpected_key", full, replace(`"repo"`, `"marker":0,"repo"`), 2, "invalid_selector"},
		{"null", full, "null", 2, "target_count"},
		{"too_few", full, "[]", 2, "target_count"},
		{"too_many", full, strings.TrimSuffix(valid, "]") + "," + row(4) + "]", 2, "target_count"},
		{"duplicate_repo", full, replace("synthetic/target2", "SYNTHETIC/target1"), 2, "duplicate_target"},
		{"duplicate_id", full, replace(`"repository_id":2`, `"repository_id":1`), 2, "duplicate_target"},
		{"duplicate_checkout", full, replace(`"checkout":"target2"`, `"checkout":"target1"`), 2, "duplicate_target"},
		{"bad_checkout", full, replace(`"checkout":"target1"`, `"checkout":"../private-marker"`), 2, "invalid_selector"},
		{"bad_commit", full, replace(sha, "abbrev"), 2, "invalid_selector"},
		{"bad_repo", full, replace("synthetic/target1", "synthetic/.."), 2, "invalid_selector"},
		{"bad_id", full, replace(`"repository_id":1`, `"repository_id":0`), 2, "invalid_selector"},
		{"bad_tree", full, replace(`"tree":"`+sha, `"tree":"short`), 2, "invalid_selector"},
		{"missing_guard", full, replace(`,"guard":"approved"`, ""), 2, "invalid_selector"},
		{"bad_ref", full, replace("refs/heads/main", "refs/heads/../main"), 2, "invalid_selector"},
		{"guard_denied", full, replace("approved", "denied"), 3, "guard_denied"},
		{"unknown_visibility", full, replace("PRIVATE", "UNKNOWN"), 3, "unsupported_visibility"},
		{"public_selector", full, replace("PRIVATE", "PUBLIC"), 3, "unsupported_visibility"},
		{"denied_then_invalid", full, batch(denied, row(2), "{}"), 2, "invalid_selector"},
		{"invalid_then_denied", full, batch("{}", row(2), denied), 2, "invalid_selector"},
		{"public_then_duplicate", full, batch(public, row(2), row(2)), 2, "duplicate_target"},
		{"duplicate_then_public", full, batch(row(2), row(2), public), 2, "duplicate_target"},
		{"duplicate_then_invalid", full, batch(row(1), row(1), "{}"), 2, "invalid_selector"},
		{"invalid_then_duplicate", full, batch("{}", row(1), row(1)), 2, "invalid_selector"},
		{"denied_then_public", full, batch(denied, row(2), public), 3, "unsupported_visibility"},
		{"public_then_denied", full, batch(public, row(2), denied), 3, "unsupported_visibility"},
		{"ordinary_help", "--help", valid, 0, ""},
		{"ordinary_checkout", workspace + " " + outputs, valid, 3, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			bin := t.TempDir()
			log := filepath.Join(bin, "calls")
			write := func(path, data string, mode os.FileMode) {
				t.Helper()
				if os.WriteFile(path, []byte(data), mode) != nil {
					t.Fatal("fixture write failed")
				}
			}
			t.Setenv("PATH", bin)
			t.Setenv("PREFLIGHT_CALLS", log)
			for _, tool := range []string{"git", "gh"} {
				write(filepath.Join(bin, tool), "#!/bin/sh\necho "+tool+" >> \"$PREFLIGHT_CALLS\"\nexit 91\n", 0700)
			}
			if os.Mkdir(workspace, 0700) != nil {
				t.Fatal("fixture workspace unavailable")
			}
			switch tc.name {
			case "missing_file":
			case "directory":
				if os.Mkdir(selector, 0700) != nil {
					t.Fatal("fixture directory unavailable")
				}
			case "symlink":
				write("original", valid, 0600)
				if os.Symlink("original", selector) != nil {
					t.Fatal("fixture symlink unavailable")
				}
			default:
				write(selector, tc.input, 0600)
			}
			before, err := os.Lstat(selector)
			if tc.name == "missing_file" && !os.IsNotExist(err) || tc.name != "missing_file" && err != nil {
				t.Fatal("invalid fixture setup")
			}
			args := strings.Fields(tc.args)
			wantOut, wantErr, wantCalls := "", "error: deps scan code="+tc.reason+"\n", ""
			entries := []string{"dispatch", "deps", "direct"}
			switch tc.name {
			case "ordinary_help":
				wantOut, wantErr = depsUsage, ""
				entries = entries[:2]
			case "ordinary_checkout":
				wantErr = "error: destination must be the exact verified workspace Git checkout (V7 fail-closed, aborting write)\n"
				wantCalls = "git\n"
			}
			for _, entry := range entries {
				write(log, "", 0600)
				var stdout, stderr bytes.Buffer
				var code int
				start := time.Now()
				switch entry {
				case "dispatch":
					code = dispatch(append([]string{"--wfctl-cli", "portfolio", "deps", "scan"}, args...), &stdout, &stderr)
				case "deps":
					code = runDepsCmd(t.Context(), append([]string{"scan"}, args...), &stdout, &stderr)
				case "direct":
					code = runDepsScanCmd(t.Context(), slices.Clone(args), &stdout, &stderr)
				}
				calls, err := os.ReadFile(log)
				if err != nil || string(calls) != wantCalls {
					t.Fatalf("%s unexpected subprocess trace", entry)
				}
				if time.Since(start) > 30*time.Second || code != tc.exit || stdout.String() != wantOut || stderr.String() != wantErr {
					t.Fatalf("%s unexpected exit or streams", entry)
				}
				for _, dir := range []string{".", workspace} {
					for _, p := range []string{"batch", "docs", "receipt.json", "--targets", "--out-receipt"} {
						if _, err := os.Lstat(filepath.Join(dir, p)); !os.IsNotExist(err) {
							t.Fatalf("%s unexpected output", entry)
						}
					}
				}
				after, err := os.Lstat(selector)
				if before == nil {
					if !os.IsNotExist(err) {
						t.Fatal("missing selector created")
					}
				} else if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) {
					t.Fatal("selector changed")
				} else if before.Mode().IsRegular() {
					if b, err := os.ReadFile(selector); err != nil || string(b) != tc.input {
						t.Fatal("selector bytes changed")
					}
				}
			}
		})
	}
}
