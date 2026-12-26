package deps

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/scanner"
)

// Workflow v0.80.25 cmd/wfctl/plugin_lockfile.go stores the repository and
// installed binary checksum in versionless locks. A v1 platform SHA covers
// the archive instead. The legacy fixture has no companion manifest.
func TestWfctlLegacyRepositoryLock(t *testing.T) {
	const (
		lock         = ".wfctl-lock.yaml"
		provider     = "fixture-org/workflow-plugin-moonbeam"
		consumer     = "fixture-org/consumer"
		ref          = "refs/heads/main"
		digest       = "sha256:7b25cb3c852a5c701ce6e6ec443a126cd6a7cfa159e6debf3dab0059b10f4b9e"
		queryMark    = "fixture-only-query-391"
		fragmentMark = "fixture-only-fragment-391"
		suffix       = "?view=" + queryMark + "#" + fragmentMark
		inferable    = "workflow-plugin-lunar-fixture"
		invented     = "GoCodeAlone/" + inferable
	)
	raw, err := os.ReadFile("testdata/wfctl-v0.80.25-repository.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// An explicit, unsupported repository must override the name heuristic.
	unmapped := strings.Replace(string(raw), "moonbeam:", inferable+":", 1)
	unmapped = strings.Replace(unmapped, provider, "https://packages.invalid/fixture/lunar"+suffix, 1)

	checkClean := func(t *testing.T, surface, text string, err error) {
		t.Helper()
		value := strings.ToLower(text + fmt.Sprint(err))
		if strings.Contains(value, queryMark) || strings.Contains(value, fragmentMark) {
			t.Fatalf("repository query or fragment leaked through %s", surface)
		}
		if err != nil {
			t.Fatalf("%s: %v", surface, err)
		}
	}
	checkRendered := func(t *testing.T, cat *Catalog, target string) {
		t.Helper()
		checkClean(t, "dependency facts and findings", fmt.Sprint(cat.Edges, cat.Issues, cat.Repos), nil)
		var out strings.Builder
		err := WriteJSON(&out, cat)
		checkClean(t, "catalog JSON", out.String(), err)
		out.Reset()
		err = WriteMarkdown(&out, cat)
		checkClean(t, "catalog Markdown", out.String(), err)
		opts := QueryOptions{IncludeUnverified: true}
		results, err := json.Marshal([]any{ReverseDeps(cat, target, opts), CascadeOrder(cat, target, opts)})
		checkClean(t, "reverse and cascade JSON", string(results), err)
	}

	checkEdge := func(t *testing.T, e Edge, sha string) {
		t.Helper()
		if e.ConsumerRepo != consumer || e.ConsumerPath != lock || e.SourceRef != ref || e.SourceSHA != sha ||
			e.Kind != KindWfctlLock || e.Scope != ScopeRuntime || e.Provider != provider || e.ProviderRepo != provider ||
			e.Version != "v1.2.3" || e.Digest != digest {
			t.Errorf("unexpected legacy edge: %+v", e)
		}
		if e.Provenance.Parser != lock || e.Provenance.Field != "plugins.moonbeam" ||
			!strings.Contains(strings.ToLower(e.Provenance.Note), "binary") {
			t.Errorf("missing installed binary provenance: %+v", e.Provenance)
		}
	}

	for _, tc := range []struct{ name, body string }{
		{"repository", string(raw)},
		{"url", strings.Replace(string(raw), provider, "https://github.com/"+provider+".git"+suffix, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sha := strings.Repeat("a", 40)
			edges, issues, parsed := ParseWfctlLockfile(consumer, lock, ref, sha, []byte(tc.body))
			checkRendered(t, &Catalog{Edges: edges, Issues: issues}, provider)
			if len(edges) != 1 || len(issues) != 0 || parsed == nil || parsed.Plugins["moonbeam"] != "v1.2.3" {
				t.Fatalf("expected one legacy pin, got %d edges, %d issues", len(edges), len(issues))
			}
			checkEdge(t, edges[0], sha)
			if parsed.Config != nil {
				entry := parsed.Config.Plugins["moonbeam"]
				if entry.Source != "" || len(entry.Platforms) != 0 || parsed.Config.LockfileSHA256 != "" || parsed.Config.SourceManifestSHA256 != "" {
					t.Error("legacy repository fabricated canonical source, archives or integrity metadata")
				}
			}
		})
	}

	t.Run("explicit unresolved repository beats inferred name", func(t *testing.T) {
		edges, issues, _ := ParseWfctlLockfile(consumer, lock, ref, strings.Repeat("a", 40), []byte(unmapped))
		cat := &Catalog{Edges: edges, Issues: issues}
		checkRendered(t, cat, inferable)
		if !slices.ContainsFunc(issues, func(i Issue) bool {
			return i.ConsumerRepo == consumer && i.ConsumerPath == lock && i.Code != "" && i.Severity == SeverityError
		}) {
			t.Error("unresolved repository needs a structured scan error")
		}
		for _, e := range edges {
			if e.ProviderRepo != "" || e.Scope != ScopeUnverified || TargetMatchesEdge(invented, e) {
				t.Error("unresolved repository became a verified or inferred provider")
			}
		}
	})

	t.Run("v1 archives with equal checksums", func(t *testing.T) {
		const sha = "1111111111111111111111111111111111111111"
		const source = "fixture-org/platform-provider"
		body := fmt.Sprintf(`version: 1
plugins:
  moonbeam:
    version: v1.2.3
    source: github.com/%s
    platforms:
      linux-amd64: {url: https://example.test/amd64.tar.gz, sha256: %s}
      linux-arm64: {url: https://example.test/arm64.tar.gz, sha256: %s}
`, source, strings.TrimPrefix(digest, "sha256:"), strings.TrimPrefix(digest, "sha256:"))
		edges, issues, _ := ParseWfctlLockfile(consumer, lock, ref, sha, []byte(body))
		if len(issues) != 0 || len(edges) != 2 {
			t.Fatalf("v1 platform edges=%+v issues=%+v", edges, issues)
		}
		cat := Catalog{Edges: append(edges, edges[0])}
		cat.Normalize()
		if len(cat.Edges) != 2 {
			t.Fatalf("expected one edge per platform, got %+v", cat.Edges)
		}
		for i, platform := range []string{"linux-amd64", "linux-arm64"} {
			e := cat.Edges[i]
			if e.ProviderRepo != source || e.SourceRef != ref || e.SourceSHA != sha ||
				e.Kind != KindWfctlLock || e.Scope != ScopeRuntime || e.Digest != digest ||
				e.Provenance.Field != "plugins.moonbeam.platforms."+platform || e.Provenance.Note != "platform="+platform {
				t.Errorf("v1 %s archive provenance: %+v", platform, e)
			}
		}
	})

	t.Run("reverse and incomplete", func(t *testing.T) {
		requireGit(t)
		ws := t.TempDir()
		census := scanner.OrgCensus{Organization: "fixture-org", Expected: 4}
		var repos []scanner.Repo
		add := func(name, body string) string {
			t.Helper()
			dir := filepath.Join(ws, name)
			repo := "fixture-org/" + name
			remote := "https://github.com/" + repo + ".git"
			sha := initGitRepoWithFiles(t, dir, remote, map[string]string{lock: body})
			repos = append(repos, scanner.Repo{Path: dir, Remote: remote})
			census.Repos = append(census.Repos, scanner.OrgRepo{Name: repo, Visibility: "PUBLIC", DefaultBranch: "main", DefaultSHA: sha})
			return sha
		}
		sha := add("consumer", string(raw))
		add("unresolved", "plugins:\n  moonbeam:\n    version: v1.2.3\n")
		add("ambiguous", string(raw)+"        repository: https://github.com/fixture-org/other"+suffix+"\n")
		add("unmapped", unmapped)

		var log strings.Builder
		cat, err := ScanWorkspace(ws, ScanOptions{Repos: repos, Census: &census, LogWriter: &log})
		checkClean(t, "scan diagnostics", log.String(), err)
		checkRendered(t, cat, inferable)
		if result := ReverseDeps(cat, invented, QueryOptions{IncludeUnverified: true}); len(result.MatchedEdges) != 0 {
			t.Error("inferred repository acquired an unrelated consumer")
		}
		reverse := ReverseDeps(cat, provider, QueryOptions{})
		if len(reverse.MatchedEdges) != 1 || len(reverse.DirectConsumers) != 1 || reverse.DirectConsumers[0].Repo != consumer {
			t.Errorf("expected one verified direct consumer, got %+v", reverse.DirectConsumers)
		} else {
			checkEdge(t, reverse.MatchedEdges[0], sha)
		}
		incomplete := []string{"fixture-org/ambiguous", "fixture-org/unmapped", "fixture-org/unresolved"}
		if cat.Census.Status != "complete" || cat.Summary.ReposScanned != 1 || !reverse.CatalogIncomplete ||
			!slices.Equal(reverse.IncompleteRepos, incomplete) {
			t.Errorf("unexpected coverage: %+v incomplete=%v", cat.Summary, reverse.IncompleteRepos)
		}
		for _, repo := range incomplete {
			if !slices.ContainsFunc(cat.Issues, func(i Issue) bool { return i.ConsumerRepo == repo && i.ConsumerPath == lock && i.Code != "" }) {
				t.Errorf("%s missing structured lock issue", repo)
			}
			for _, e := range cat.Edges {
				if e.ConsumerRepo == repo && (e.Scope != ScopeUnverified || e.ProviderRepo != "") {
					t.Errorf("invented resolved provider for %s: %+v", repo, e)
				}
			}
		}
	})
}
