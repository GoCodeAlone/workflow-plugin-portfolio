//go:build ignore

package main

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

func TestVerifySelectorEvents(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		t.Run(goos, func(t *testing.T) {
			expected, err := expectedSelectorTests(goos)
			if err != nil {
				t.Fatal(err)
			}
			wantCount := 64
			if goos == "windows" {
				wantCount = 1
			}
			if len(expected) != wantCount {
				t.Fatalf("expected census drift: %d", len(expected))
			}
			event := func(action, name string) testEvent {
				return testEvent{Action: action, Test: name, Package: selectorPackage}
			}
			complete := []testEvent{event("start", "")}
			var roots []string
			for name := range expected {
				if !strings.Contains(name, "/") {
					roots = append(roots, name)
				}
			}
			sort.Strings(roots)
			for _, root := range roots {
				complete = append(complete, event("run", root), event("output", root))
				var leaves []string
				for name := range expected {
					if strings.HasPrefix(name, root+"/") {
						leaves = append(leaves, name)
					}
				}
				sort.Strings(leaves)
				for _, leaf := range leaves {
					complete = append(complete, event("run", leaf), event("output", leaf), event("pass", leaf))
				}
				complete = append(complete, event("pass", root))
			}
			complete = append(complete, event("pass", ""))
			check := func(t *testing.T, events []testEvent, suffix string, want bool) {
				t.Helper()
				var b bytes.Buffer
				e := json.NewEncoder(&b)
				for _, event := range events {
					if err := e.Encode(event); err != nil {
						t.Fatal(err)
					}
				}
				b.WriteString(suffix)
				n, err := verifySelectorEvents(&b, goos)
				if want && (err != nil || n != wantCount) || !want && err == nil {
					t.Fatalf("unexpected result %d %v", n, err)
				}
			}
			t.Run("complete", func(t *testing.T) { check(t, complete, "", true) })
			t.Run("missing-test", func(t *testing.T) {
				if goos == "windows" {
					check(t, []testEvent{complete[0], complete[len(complete)-1]}, "", false)
				} else {
					check(t, append(append([]testEvent{}, complete[:3]...), complete[6:]...), "", false)
				}
			})
			t.Run("missing-package-pass", func(t *testing.T) {
				check(t, complete[:len(complete)-1], "", false)
			})
			t.Run("duplicate-pass", func(t *testing.T) {
				pass := 3
				if goos != "windows" {
					pass = 5
				}
				check(t, append(append([]testEvent{}, complete[:pass+1]...), complete[pass:]...), "", false)
			})
			for _, action := range []string{"skip", "fail", "unknown"} {
				t.Run(action, func(t *testing.T) {
					bad := append([]testEvent{}, complete...)
					bad[3].Action = action
					check(t, bad, "", false)
				})
			}
			if goos != "windows" {
				t.Run("child-before-parent", func(t *testing.T) {
					bad := append([]testEvent{complete[0]}, complete[3:6]...)
					bad = append(bad, complete[1:3]...)
					bad = append(bad, complete[6:]...)
					check(t, bad, "", false)
				})
				t.Run("parent-pass-before-child", func(t *testing.T) {
					end := 3
					for complete[end].Action != "pass" || complete[end].Test != roots[0] {
						end++
					}
					bad := append(append([]testEvent{}, complete[:3]...), complete[end])
					bad = append(bad, complete[3:end]...)
					bad = append(bad, complete[end+1:]...)
					check(t, bad, "", false)
				})
			}
			t.Run("output-after-pass", func(t *testing.T) {
				pass := 3
				if goos != "windows" {
					pass = 5
				}
				bad := append(append([]testEvent{}, complete[:pass+1]...), event("output", complete[pass].Test))
				bad = append(bad, complete[pass+1:]...)
				check(t, bad, "", false)
			})
			t.Run("unexpected-test", func(t *testing.T) {
				bad := append([]testEvent{}, complete...)
				bad[1].Test = "Unexpected"
				check(t, bad, "", false)
			})
			t.Run("wrong-package", func(t *testing.T) {
				bad := append([]testEvent{}, complete...)
				bad[1].Package = "other/package"
				check(t, bad, "", false)
			})
			t.Run("truncated-json", func(t *testing.T) { check(t, complete, "{", false) })
			t.Run("oversized", func(t *testing.T) { check(t, complete, strings.Repeat(" ", 16<<20), false) })
		})
	}
	if _, err := verifySelectorEvents(strings.NewReader(""), "freebsd"); err == nil {
		t.Fatal("unexpected OS admitted")
	}
}
