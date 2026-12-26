package deps

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/scanner"
)

func TestWfctlLegacyPinBoundary(t *testing.T) {
	const (
		repo     = "fixture-org/consumer"
		lock     = ".wfctl-lock.yaml"
		name     = "workflow-plugin-lunar"
		target   = "fixture-org/moonbeam"
		mark     = "fixture-only-private-391"
		manifest = "version: 1\nplugins:\n  - name: " + name + "\n    version: v1.2.3\n"
		legacy   = "repository: " + target
		source   = "source: github.com/" + target
		platform = "platforms: {linux-amd64: {sha256: abc}}"
		suffix   = "?view=%2F" + mark + "#" + mark
	)
	for _, tc := range []struct {
		id, header, fields, pin, want string
	}{
		{"absent", "", legacy, "1.2.3", target},
		{"bare-git", "", "repository: '" + target + ".git" + suffix + "'", "v1.2.3", target},
		{"https", "", "repository: 'https://github.com/" + target + suffix + "'", "v1.2.3", target},
		{"https-git", "0", "repository: 'https://github.com/Fixture-Org/Moonbeam.git" + suffix + "'", "v1.2.3", target},
		{"explicit-zero", "0", legacy, "v1.2.3-rc.1+build.5", target},
		{"zero-source", "0", source, "v1.2.3", target},
		{"zero-platform", "0", platform, "v1.2.3", "GoCodeAlone/" + name},
		{"v1", "1", source + ", " + platform, "v1.2.3", target},
		{"v1-source", "1", source, "v1.2.3", target},
		{"v1-platform", "1", platform, "v1.2.3", "GoCodeAlone/" + name},
		{"v1-repository", "1", legacy, "v1.2.3", ""},
		{"v1-repository-suffix", "1", "repository: '" + target + suffix + "'", "v1.2.3", ""},
		{"v1-mixed", "1", legacy + ", " + source, "v1.2.3", ""},
		{"v1-archives", "1", legacy + ", " + platform, "v1.2.3", ""},
		{"v2-repository", "2", legacy, "v1.2.3", ""},
		{"v1-null-repository", "1", "repository: null, " + source, "v1.2.3", ""},
		{"zero-mixed", "0", legacy + ", " + source, "v1.2.3", ""},
		{"zero-archives", "0", legacy + ", " + platform, "v1.2.3", ""},
		{"null-source", "", legacy + ", source: null", "v1.2.3", ""},
		{"empty-source", "0", legacy + ", source: ''", "v1.2.3", ""},
		{"null-platforms", "0", legacy + ", platforms: null", "v1.2.3", ""},
		{"empty-platforms", "", legacy + ", platforms: {}", "v1.2.3", ""},
		{"encoded-owner", "", "repository: 'https://github.com/%66ixture-org/moonbeam" + suffix + "'", "v1.2.3", ""},
		{"encoded-repo", "0", "repository: 'fixture-org/%6doonbeam" + suffix + "'", "v1.2.3", ""},
		{"encoded-separator", "", "repository: https://github.com/fixture-org%2Fmoonbeam", "v1.2.3", ""},
		{"encoded-suffix", "", legacy + "%2egit", "v1.2.3", ""},
		{"dot-segment", "", legacy + "/../other", "v1.2.3", ""},
		{"trailing-slash", "", legacy + "/", "v1.2.3", ""},
		{"padded", "", "repository: ' " + target + " '", "v1.2.3", ""},
		{"null", "null", legacy, "v1.2.3", ""},
		{"float", "1.0", legacy, "v1.2.3", ""},
		{"quoted", "'0'", legacy, "v1.2.3", ""},
		{"negative", "-1", legacy, "v1.2.3", ""},
		{"branch", "0", legacy, "main", ""},
		{"partial", "", legacy, "v1.2", ""},
		{"invalid-prerelease", "", legacy, "v1.2.3-01", ""},
		{"url", "", legacy, "https://user:" + mark + "@example.invalid/v1.2.3", ""},
		{"bad-build", "0", legacy, "v1.2.3+" + mark + "/private", ""},
	} {
		t.Run(tc.id, func(t *testing.T) {
			body := fmt.Sprintf("plugins:\n  %s: {%s, version: %q}\n", name, tc.fields, tc.pin)
			if tc.header != "" {
				body = "version: " + tc.header + "\n" + body
			}
			edges, issues, parsed := ParseWfctlLockfile(repo, lock, "main", "abc", []byte(body))
			if tc.want != "" {
				if len(issues) != 0 || len(edges) != 1 || edges[0].ProviderRepo != tc.want || edges[0].Version != tc.pin || parsed == nil || parsed.Plugins[name] != tc.pin {
					t.Fatal("lost explicit pin or canonical control")
				}
				if raw, err := json.Marshal([]any{parsed, edges}); err != nil || strings.Contains(string(raw), mark) {
					t.Fatal("repository suffix retained in accepted lock")
				}
				return
			}
			if len(edges) != 0 || len(issues) != 1 || issues[0].Severity != SeverityError {
				t.Fatal("expected an incomplete result without an inferred edge")
			}
			switch tc.id {
			case "null", "float", "quoted", "negative":
				if parsed != nil || issues[0].Code != "manifest_parse_error" {
					t.Fatal("invalid schema version accepted")
				}
			default:
				if parsed == nil || parsed.Config == nil || issues[0].Code != "wfctl_lock_unresolved_plugin" ||
					issues[0].ConsumerRepo != repo || issues[0].ConsumerPath != lock {
					t.Fatal("expected a scoped plugin issue and a usable lock for reconciliation")
				}
				if _, ok := parsed.Plugins[name]; ok {
					t.Error("invalid pin available to reconciliation")
				}
				if _, ok := parsed.Config.Plugins[name]; ok {
					t.Error("invalid pin retained in canonical view")
				}
			}
			_, _, m := ParseWfctlManifest(repo, "wfctl.yaml", "main", "abc", []byte(manifest))
			if m == nil || m.Plugins[name] == "" {
				t.Fatal("missing paired control")
			}
			pair := ReconcileWfctlPair(repo, m, parsed)
			if parsed != nil && !slices.ContainsFunc(pair, func(i Issue) bool {
				return i.Code == "wfctl_lock_missing_plugin" && i.Severity == SeverityWarning &&
					i.ConsumerRepo == repo && i.ConsumerPath == lock && strings.Contains(i.Message, name)
			}) {
				t.Error("paired manifest did not report the rejected pin as missing")
			}
			raw, err := json.Marshal([]any{parsed, issues, pair})
			if err != nil || strings.Contains(string(raw), mark) {
				t.Fatal("unsafe parsed lock or diagnostic")
			}
		})
	}
	t.Run("paired catalog", func(t *testing.T) {
		requireGit(t)
		root := t.TempDir()
		dir := filepath.Join(root, "consumer")
		remote := "https://github.com/" + repo + ".git"
		body := "version: 0\nplugins:\n  " + name + ": {" + legacy + ", version: 'v1.2.3-" + mark + "/bad'}\n"
		sha := initGitRepoWithFiles(t, dir, remote, map[string]string{"wfctl.yaml": manifest, lock: body})
		census := scanner.OrgCensus{Organization: "fixture-org", Expected: 1, Repos: []scanner.OrgRepo{{Name: repo, DefaultBranch: "main", DefaultSHA: sha}}}
		cat, err := ScanWorkspace(root, ScanOptions{Repos: []scanner.Repo{{Path: dir, Remote: remote}}, Census: &census})
		if err != nil || cat.Summary.ReposIncomplete != 1 || len(cat.Edges) != 1 || cat.Edges[0].Kind != KindWfctlPlugin {
			t.Fatal("expected incomplete repository with only the manifest edge")
		}
		var buf strings.Builder
		if WriteJSON(&buf, cat) != nil || WriteMarkdown(&buf, cat) != nil || strings.Contains(buf.String(), mark) || !strings.Contains(buf.String(), "wfctl_lock_missing_plugin") {
			t.Fatal("paired scan diagnostics missing or unsafe")
		}
	})

	// Keep the name, repository and release valid so only the binary digest
	// determines admission. The optional string field decodes null and '' as
	// absent. A nonempty string must normalize to exactly 64 hex digits.
	hex := strings.Repeat("ab", 32)
	digest := "sha256:" + hex
	unsafeDigest := "'fixture-only-value=" + mark + "'"
	for _, tc := range []struct {
		id, scalar, sibling string
		reject              bool
	}{
		{"omitted", "", "", false},
		{"null", "null", "", false},
		{"empty", "''", "", false},
		{"bare", hex, "", false},
		{"prefixed", "'" + strings.ToUpper(digest) + "'", "", false},
		{"blank", "' '", "", true},
		{"short", hex[:63], "", true},
		{"long", hex + "0", "", true},
		{"nonhex", hex[:63] + "g", "", true},
		{"private-marker", unsafeDigest, "", true},
		// The parser sorts plugin names. Exercise deletion on both sides.
		{"valid-first", unsafeDigest, "alpha", true},
		{"valid-last", unsafeDigest, "zenith", true},
	} {
		t.Run("digest-"+tc.id, func(t *testing.T) {
			fields := legacy + ", version: v1.2.3"
			if tc.scalar != "" {
				fields += ", sha256: " + tc.scalar
			}
			body := "plugins:\n  " + name + ": {" + fields + "}\n"
			paired := manifest
			const siblingRepo = "fixture-org/solar"
			if tc.sibling != "" {
				body += "  " + tc.sibling + ": {repository: " + siblingRepo + ", version: v2.3.4, sha256: " + hex + "}\n"
				paired += "  - name: " + tc.sibling + "\n    version: v2.3.4\n"
			}
			edges, issues, parsed := ParseWfctlLockfile(repo, lock, "main", "abc", []byte(body))
			_, manifestIssues, m := ParseWfctlManifest(repo, "wfctl.yaml", "main", "abc", []byte(paired))
			if parsed == nil || parsed.Config == nil || m == nil || m.Config == nil || len(manifestIssues) != 0 ||
				m.Plugins[name] != "v1.2.3" || (tc.sibling != "" && m.Plugins[tc.sibling] != "v2.3.4") {
				t.Fatal("expected parseable lock and matching manifest controls")
			}
			pair := ReconcileWfctlPair(repo, m, parsed)
			raw, err := json.Marshal([]any{parsed, edges, issues, pair})
			if err != nil || strings.Contains(strings.ToLower(string(raw)), mark) {
				t.Fatal("digest marker leaked through lock, edge or diagnostics")
			}
			var missing int
			for _, issue := range pair {
				// Legacy records need not carry canonical manifest integrity.
				if issue.Code == "wfctl_lock_manifest_sha_mismatch" {
					continue
				}
				if issue.Code != "wfctl_lock_missing_plugin" || issue.Severity != SeverityWarning ||
					issue.ConsumerRepo != repo || issue.ConsumerPath != lock || !strings.Contains(issue.Message, fmt.Sprintf("%q", name)) {
					t.Fatal("unexpected paired diagnostic for binary digest")
				}
				missing++
			}
			wantName, wantRepo, version := name, target, "v1.2.3"
			wantRaw, wantDigest, note := "", "", ""
			if tc.reject {
				if len(issues) != 1 || issues[0].Code != "wfctl_lock_unresolved_plugin" || issues[0].Severity != SeverityError ||
					issues[0].ConsumerRepo != repo || issues[0].ConsumerPath != lock || missing != 1 {
					t.Fatal("expected one scoped rejection and one missing pin")
				}
				if tc.sibling == "" {
					if len(edges) != 0 || len(parsed.Plugins) != 0 || len(parsed.Config.Plugins) != 0 {
						t.Fatal("rejected digest survived in an edge or lock view")
					}
					return
				}
				wantName, wantRepo, version = tc.sibling, siblingRepo, "v2.3.4"
				wantRaw = hex
			} else {
				if len(issues) != 0 || missing != 0 {
					t.Fatal("valid digest control rejected")
				}
				switch tc.id {
				case "bare":
					wantRaw = hex
				case "prefixed":
					wantRaw = strings.ToUpper(digest)
				}
			}
			if wantRaw != "" {
				wantDigest, note = digest, "installed binary SHA-256"
			}
			want := Edge{
				ConsumerRepo: repo, ConsumerPath: lock, SourceRef: "main", SourceSHA: "abc",
				Kind: KindWfctlLock, Scope: ScopeRuntime, Provider: wantRepo, ProviderRepo: wantRepo,
				Version: version, Digest: wantDigest, Provenance: Provenance{Parser: lock, Field: "plugins." + wantName, Note: note},
			}
			p, present := parsed.Config.Plugins[wantName]
			if len(edges) != 1 || edges[0] != want || len(parsed.Plugins) != 1 || parsed.Plugins[wantName] != version ||
				len(parsed.Config.Plugins) != 1 || !present || p.Version != version || p.SHA256 != wantRaw || p.Source != "" || len(p.Platforms) != 0 {
				t.Fatal("expected only the exact accepted binary pin in both lock views and edge")
			}
		})
	}
}
