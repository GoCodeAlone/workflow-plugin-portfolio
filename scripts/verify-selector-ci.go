//go:build ignore

// Verify exact native selector test outcomes from uncached go test -json output.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

const selectorPackage = "github.com/GoCodeAlone/workflow-plugin-portfolio/cmd/portfolio"

type testEvent struct {
	Action  string
	Package string
	Test    string
}

func expectedSelectorTests(goos string) (map[string]bool, error) {
	expected := make(map[string]bool)
	switch goos {
	case "linux", "darwin":
		expected["TestDepsScanBoundedRefusal"] = true
		for _, name := range []string{
			"selector_first",
			"selector_last_equals",
			"receipt_first",
			"no_selector",
			"no_receipt",
			"missing_value",
			"missing_receipt_value",
			"help_as_selector_value",
			"help_before_receipt",
			"empty_value",
			"swallowed_targets",
			"swallowed_receipt",
			"duplicate_option",
			"duplicate_receipt",
			"no_workspace",
			"extra_argument",
			"missing_outputs",
			"alias",
			"selector_inside_workspace",
			"selector_as_output",
			"workspace_as_output",
			"outside_workspace",
			"missing_file",
			"directory",
			"symlink",
			"too_large",
			"malformed",
			"trailing_json",
			"duplicate_key",
			"unexpected_key",
			"null",
			"too_few",
			"too_many",
			"duplicate_repo",
			"duplicate_id",
			"duplicate_checkout",
			"bad_checkout",
			"bad_commit",
			"bad_repo",
			"bad_id",
			"bad_tree",
			"missing_guard",
			"bad_ref",
			"guard_denied",
			"unknown_visibility",
			"public_selector",
			"denied_then_invalid",
			"invalid_then_denied",
			"public_then_duplicate",
			"duplicate_then_public",
			"duplicate_then_invalid",
			"invalid_then_duplicate",
			"denied_then_public",
			"public_then_denied",
			"ordinary_help",
			"ordinary_checkout",
		} {
			expected["TestDepsScanBoundedRefusal/"+name] = true
		}
		expected["TestSelectorPostLstatOpen"] = true
		for _, name := range []string{"regular", "fifo", "same_inode_symlink", "different_regular", "limit", "limit_plus_one"} {
			expected["TestSelectorPostLstatOpen/"+name] = true
		}
	case "windows":
		expected["TestSelectorOpenUnsupported"] = true
	default:
		return nil, fmt.Errorf("unsupported qualification OS %q", goos)
	}
	return expected, nil
}

func verifySelectorEvents(r io.Reader, goos string) (int, error) {
	expected, err := expectedSelectorTests(goos)
	if err != nil {
		return 0, err
	}
	runs, passes := make(map[string]bool), make(map[string]bool)
	packageStarted, packagePassed := false, false
	const maxEvents = 16 << 20
	bounded := &io.LimitedReader{R: r, N: maxEvents + 1}
	decoder := json.NewDecoder(bounded)
	for {
		var e testEvent
		if err := decoder.Decode(&e); err == io.EOF {
			break
		} else if err != nil {
			return 0, fmt.Errorf("invalid test event: %w", err)
		}
		if e.Package != selectorPackage || packagePassed {
			return 0, fmt.Errorf("unexpected package or event after package pass")
		}
		if e.Test == "" {
			switch e.Action {
			case "start":
				if packageStarted {
					return 0, fmt.Errorf("duplicate package start")
				}
				packageStarted = true
			case "output":
				if !packageStarted {
					return 0, fmt.Errorf("output before package start")
				}
			case "pass":
				if !packageStarted || len(passes) != len(expected) {
					return 0, fmt.Errorf("package passed without all expected tests")
				}
				packagePassed = true
			default:
				return 0, fmt.Errorf("unexpected package action %q", e.Action)
			}
			continue
		}
		if !packageStarted || !expected[e.Test] || passes[e.Test] {
			return 0, fmt.Errorf("unexpected test %q", e.Test)
		}
		root, _, child := strings.Cut(e.Test, "/")
		if child && (!runs[root] || passes[root]) {
			return 0, fmt.Errorf("child %q outside active parent %q", e.Test, root)
		}
		switch e.Action {
		case "run":
			if runs[e.Test] {
				return 0, fmt.Errorf("duplicate run %q", e.Test)
			}
			runs[e.Test] = true
		case "output":
			if !runs[e.Test] {
				return 0, fmt.Errorf("output before run %q", e.Test)
			}
		case "pass":
			if !runs[e.Test] || passes[e.Test] {
				return 0, fmt.Errorf("invalid pass %q", e.Test)
			}
			if !child {
				for name := range expected {
					if strings.HasPrefix(name, root+"/") && !passes[name] {
						return 0, fmt.Errorf("parent %q passed before child %q", root, name)
					}
				}
			}
			passes[e.Test] = true
		default:
			return 0, fmt.Errorf("unexpected test action %q for %q", e.Action, e.Test)
		}
	}
	if bounded.N == 0 || !packagePassed || len(runs) != len(expected) || len(passes) != len(expected) {
		return 0, fmt.Errorf("incomplete selector qualification")
	}
	return len(passes), nil
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: verify-selector-ci GOOS events.jsonl")
		os.Exit(1)
	}
	f, err := os.Open(os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	count, err := verifySelectorEvents(f, os.Args[1])
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		fmt.Fprintf(os.Stderr, "selector qualification failed: %v; close: %v\n", err, closeErr)
		os.Exit(1)
	}
	fmt.Printf("Selector qualification %s: %d exact named RUN/PASS events, no skip/fail\n", os.Args[1], count)
}
