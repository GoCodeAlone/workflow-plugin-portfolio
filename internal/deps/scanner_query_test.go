package deps

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/scanner"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary unavailable")
	}
}

func initGitRepoWithFiles(t *testing.T, dir, remote string, files map[string]string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if remote != "" {
		run("remote", "add", "origin", remote)
	}
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("add", ".")
	run("commit", "-q", "-m", "initial default branch manifests")
	sha := run("rev-parse", "HEAD")
	// Simulate fetched remote default ref origin/main so default-branch provenance is authoritative.
	run("update-ref", "refs/remotes/origin/main", sha)
	return sha
}

// TestScanWorkspace_DefaultBranchIsolationAndPrivacy proves:
//  1. Scans read from the resolved default-branch commit tree (not dirty working
//     tree edits or checked-out feature branches).
//  2. Archived repos, vendored/archive directories, .env secrets, and credential
//     userinfo in remotes are excluded/sanitized.
//  3. Missing/inaccessible repos are reported explicitly as incomplete.
//  4. Repeated scans with differently ordered repo inputs emit byte-identical
//     JSON and Markdown outputs.
func TestScanWorkspace_DefaultBranchIsolationAndPrivacy(t *testing.T) {
	requireGit(t)
	ws := t.TempDir()

	// Repo 1: active consumer with default branch commit + dirty feature branch edits + secrets.
	appDir := filepath.Join(ws, "sample-app")
	mainSHA := initGitRepoWithFiles(t, appDir, "https://user:TOP_SECRET_PAT@github.com/GoCodeAlone/sample-app.git", map[string]string{
		"go.mod":         "module github.com/GoCodeAlone/sample-app\n\ngo 1.26.4\n\nrequire github.com/GoCodeAlone/workflow v0.93.0\n",
		"vendor/go.mod":  "module vendor\nrequire github.com/GoCodeAlone/should-not-appear v9.9.9\n",
		"archive/go.mod": "module archive\nrequire github.com/GoCodeAlone/archived-mod v8.8.8\n",
		".env":           "API_TOKEN=ENV_SECRET_DO_NOT_LEAK\n",
	})

	// Switch to a feature branch and mutate go.mod + add dirty untracked file.
	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = appDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitRun("checkout", "-q", "-b", "feature/unmerged-bump")
	if err := os.WriteFile(filepath.Join(appDir, "go.mod"), []byte("module github.com/GoCodeAlone/sample-app\n\nrequire github.com/GoCodeAlone/workflow v0.99.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun("commit", "-q", "-am", "feature branch edit")
	if err := os.WriteFile(filepath.Join(appDir, "go.mod"), []byte("module github.com/GoCodeAlone/sample-app\n\nrequire github.com/GoCodeAlone/workflow v0.88.8\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Repo 2: archived repo.
	archivedDir := filepath.Join(ws, "old-archived")
	initGitRepoWithFiles(t, archivedDir, "https://github.com/GoCodeAlone/old-archived.git", map[string]string{
		"go.mod": "module github.com/GoCodeAlone/old-archived\nrequire github.com/GoCodeAlone/workflow v0.1.0\n",
	})

	// Repo 3: missing/inaccessible repo path.
	missingDir := filepath.Join(ws, "missing-repo")

	reposOrderA := []scanner.Repo{
		{Path: appDir, Remote: "https://user:TOP_SECRET_PAT@github.com/GoCodeAlone/sample-app.git"},
		{Path: archivedDir, Remote: "https://github.com/GoCodeAlone/old-archived.git"},
		{Path: missingDir, Remote: "https://github.com/GoCodeAlone/missing-repo.git"},
	}
	reposOrderB := []scanner.Repo{reposOrderA[2], reposOrderA[1], reposOrderA[0]}

	archived := map[string]bool{"GoCodeAlone/old-archived": true}

	catA, err := ScanWorkspace(ws, ScanOptions{Repos: reposOrderA, ArchivedRepos: archived})
	if err != nil {
		t.Fatalf("ScanWorkspace A: %v", err)
	}
	catB, err := ScanWorkspace(ws, ScanOptions{Repos: reposOrderB, ArchivedRepos: archived})
	if err != nil {
		t.Fatalf("ScanWorkspace B: %v", err)
	}

	// Determinism check: JSON and Markdown must be byte-identical regardless of discovery order.
	var jsonA, jsonB, mdA, mdB bytes.Buffer
	if err := WriteJSON(&jsonA, catA); err != nil {
		t.Fatal(err)
	}
	if err := WriteJSON(&jsonB, catB); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(jsonA.Bytes(), jsonB.Bytes()) {
		t.Fatalf("JSON output is not deterministic across repo orderings:\nA:\n%s\nB:\n%s", jsonA.String(), jsonB.String())
	}
	if err := WriteMarkdown(&mdA, catA); err != nil {
		t.Fatal(err)
	}
	if err := WriteMarkdown(&mdB, catB); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mdA.Bytes(), mdB.Bytes()) {
		t.Fatalf("Markdown output is not deterministic across repo orderings")
	}

	outJSON := jsonA.String()
	outMD := mdA.String()

	// Privacy invariants: no secrets, no local temp dir paths, no vendored/archived modules.
	for _, forbidden := range []string{"TOP_SECRET_PAT", "ENV_SECRET_DO_NOT_LEAK", "should-not-appear", "archived-mod", ws, "v0.99.9", "v0.88.8"} {
		if strings.Contains(outJSON, forbidden) || strings.Contains(outMD, forbidden) {
			t.Errorf("forbidden content %q leaked into generated catalog", forbidden)
		}
	}

	// Default-branch SHA and exact v0.93.0 pin MUST be present.
	if !strings.Contains(outJSON, mainSHA) || !strings.Contains(outJSON, `"v0.93.0"`) {
		t.Fatalf("expected default branch SHA %s and v0.93.0 in JSON:\n%s", mainSHA, outJSON)
	}

	// Completeness & exclusions must be explicit.
	if catA.Summary.ReposScanned != 1 || catA.Summary.ReposIncomplete != 1 || catA.Summary.ReposExcluded != 1 {
		t.Fatalf("unexpected repo status summary: %+v", catA.Summary)
	}
	if !strings.Contains(outMD, "Incomplete / Inaccessible Repositories") || !strings.Contains(outMD, "Excluded Repositories") {
		t.Fatalf("expected incomplete and excluded sections in Markdown:\n%s", outMD)
	}

	// Round-trip ReadJSON check.
	rt, err := ReadJSON(bytes.NewReader(jsonA.Bytes()))
	if err != nil {
		t.Fatalf("ReadJSON round-trip: %v", err)
	}
	if !reflect.DeepEqual(catA, rt) {
		t.Fatalf("ReadJSON round-trip mismatch")
	}
}

func TestNormalize_DeduplicatesDuplicateEdgesAndSortsDeterministically(t *testing.T) {
	t.Parallel()
	dupEdge := Edge{
		ConsumerRepo: "GoCodeAlone/app",
		ConsumerPath: "go.mod",
		SourceRef:    "refs/heads/main",
		SourceSHA:    "aaaa",
		Provider:     "github.com/GoCodeAlone/workflow",
		ProviderRepo: "GoCodeAlone/workflow",
		Version:      "v0.93.0",
		Kind:         KindGoModule,
		Scope:        ScopeRuntime,
		Provenance:   Provenance{Parser: "go.mod", Field: "require@L5"},
	}
	otherEdge := Edge{
		ConsumerRepo: "GoCodeAlone/aaa",
		ConsumerPath: "go.mod",
		SourceRef:    "refs/heads/main",
		SourceSHA:    "bbbb",
		Provider:     "github.com/GoCodeAlone/modular",
		ProviderRepo: "GoCodeAlone/modular",
		Version:      "v1.13.4",
		Kind:         KindGoModule,
		Scope:        ScopeRuntime,
		Provenance:   Provenance{Parser: "go.mod", Field: "require@L3"},
	}

	cat := &Catalog{
		Edges: []Edge{dupEdge, otherEdge, dupEdge},
	}
	cat.Normalize()
	if len(cat.Edges) != 2 {
		t.Fatalf("expected duplicate edge removed (len=2), got %d", len(cat.Edges))
	}
	if cat.Edges[0].ConsumerRepo != "GoCodeAlone/aaa" || cat.Edges[1].ConsumerRepo != "GoCodeAlone/app" {
		t.Fatalf("edges not deterministically sorted: %+v", cat.Edges)
	}
}

func TestReverseDepsAndCascadeOrder_DiamondDAGScopeFilterAndCycles(t *testing.T) {
	t.Parallel()
	cat := &Catalog{
		Edges: []Edge{
			// Diamond DAG:
			// modular -> workflow
			// modular -> plugin-auth
			// workflow -> plugin-auth
			// workflow -> plugin-do
			// plugin-auth -> bmw
			// plugin-do -> bmw
			{ConsumerRepo: "GoCodeAlone/workflow", ConsumerPath: "go.mod", Provider: "github.com/GoCodeAlone/modular", ProviderRepo: "GoCodeAlone/modular", Version: "v1.13.4", Kind: KindGoModule, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/workflow-plugin-auth", ConsumerPath: "go.mod", Provider: "github.com/GoCodeAlone/modular/modules/eventbus/v2", ProviderRepo: "GoCodeAlone/modular", Version: "v2.12.2", Kind: KindGoModule, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/workflow-plugin-auth", ConsumerPath: "go.mod", Provider: "github.com/GoCodeAlone/workflow", ProviderRepo: "GoCodeAlone/workflow", Version: "v0.93.0", Kind: KindGoModule, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/workflow-plugin-digitalocean", ConsumerPath: "go.mod", Provider: "github.com/GoCodeAlone/workflow", ProviderRepo: "GoCodeAlone/workflow", Version: "v0.93.0", Kind: KindGoModule, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/buymywishlist", ConsumerPath: "wfctl.yaml", Provider: "GoCodeAlone/workflow-plugin-auth", ProviderRepo: "GoCodeAlone/workflow-plugin-auth", Version: "v0.5.1", Kind: KindWfctlPlugin, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/buymywishlist", ConsumerPath: "wfctl.yaml", Provider: "GoCodeAlone/workflow-plugin-digitalocean", ProviderRepo: "GoCodeAlone/workflow-plugin-digitalocean", Version: "v2.2.0", Kind: KindWfctlPlugin, Scope: ScopeRuntime},
			// Non-default scopes that must be filtered unless explicitly included:
			{ConsumerRepo: "GoCodeAlone/example-only", ConsumerPath: "examples/go.mod", Provider: "github.com/GoCodeAlone/modular", ProviderRepo: "GoCodeAlone/modular", Version: "v1.0.0", Kind: KindGoModule, Scope: ScopeExample},
			{ConsumerRepo: "GoCodeAlone/legacy-only", ConsumerPath: "legacy/go.mod", Provider: "github.com/GoCodeAlone/modular", ProviderRepo: "GoCodeAlone/modular", Version: "v0.5.0", Kind: KindGoModule, Scope: ScopeHistorical},
		},
	}
	cat.Normalize()

	// ReverseDeps default scopes exclude example & historical and report FilteredOutEdges.
	rev := ReverseDeps(cat, "GoCodeAlone/modular", QueryOptions{})
	if rev.FilteredOutEdges != 2 {
		t.Fatalf("FilteredOutEdges = %d, want 2", rev.FilteredOutEdges)
	}
	if len(rev.DirectConsumers) != 2 || rev.DirectConsumers[0].Repo != "GoCodeAlone/workflow" || rev.DirectConsumers[1].Repo != "GoCodeAlone/workflow-plugin-auth" {
		t.Fatalf("unexpected DirectConsumers: %+v", rev.DirectConsumers)
	}
	wantTransitive := []string{"GoCodeAlone/buymywishlist", "GoCodeAlone/workflow-plugin-digitalocean"}
	if !reflect.DeepEqual(rev.TransitiveConsumers, wantTransitive) {
		t.Fatalf("TransitiveConsumers = %v, want %v", rev.TransitiveConsumers, wantTransitive)
	}

	// Opting into examples exposes example-only.
	revWithEx := ReverseDeps(cat, "modular", QueryOptions{IncludeExamples: true})
	if len(revWithEx.DirectConsumers) != 3 {
		t.Fatalf("expected 3 direct consumers with IncludeExamples, got %+v", revWithEx.DirectConsumers)
	}

	// CascadeOrder on diamond DAG must respect transitive ordering:
	// Wave 1: workflow
	// Wave 2: workflow-plugin-auth, workflow-plugin-digitalocean
	// Wave 3: buymywishlist
	cascade := CascadeOrder(cat, "github.com/GoCodeAlone/modular", QueryOptions{})
	if len(cascade.Cycles) != 0 || len(cascade.BlockedByCycles) != 0 {
		t.Fatalf("unexpected cycles in DAG: %+v", cascade)
	}
	wantWaves := []CascadeWave{
		{Wave: 1, Repos: []string{"GoCodeAlone/workflow"}},
		{Wave: 2, Repos: []string{"GoCodeAlone/workflow-plugin-auth", "GoCodeAlone/workflow-plugin-digitalocean"}},
		{Wave: 3, Repos: []string{"GoCodeAlone/buymywishlist"}},
	}
	if !reflect.DeepEqual(cascade.Waves, wantWaves) {
		t.Fatalf("Cascade waves = %+v, want %+v", cascade.Waves, wantWaves)
	}

	// Cycle test: workflow -> cycle-a <-> cycle-b -> after-cycle, alongside healthy-plugin.
	cyclicCat := &Catalog{
		Edges: []Edge{
			{ConsumerRepo: "GoCodeAlone/healthy-plugin", ConsumerPath: "go.mod", Provider: "github.com/GoCodeAlone/workflow", ProviderRepo: "GoCodeAlone/workflow", Version: "v0.93.0", Kind: KindGoModule, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/cycle-a", ConsumerPath: "go.mod", Provider: "github.com/GoCodeAlone/workflow", ProviderRepo: "GoCodeAlone/workflow", Version: "v0.93.0", Kind: KindGoModule, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/cycle-b", ConsumerPath: "go.mod", Provider: "github.com/GoCodeAlone/cycle-a", ProviderRepo: "GoCodeAlone/cycle-a", Version: "v1.0.0", Kind: KindGoModule, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/cycle-a", ConsumerPath: "go.mod", Provider: "github.com/GoCodeAlone/cycle-b", ProviderRepo: "GoCodeAlone/cycle-b", Version: "v1.0.0", Kind: KindGoModule, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/after-cycle", ConsumerPath: "go.mod", Provider: "github.com/GoCodeAlone/cycle-b", ProviderRepo: "GoCodeAlone/cycle-b", Version: "v1.0.0", Kind: KindGoModule, Scope: ScopeRuntime},
		},
	}
	cyclicCat.Normalize()

	cycRes := CascadeOrder(cyclicCat, "GoCodeAlone/workflow", QueryOptions{})
	wantHealthyWaves := []CascadeWave{
		{Wave: 1, Repos: []string{"GoCodeAlone/healthy-plugin"}},
	}
	if !reflect.DeepEqual(cycRes.Waves, wantHealthyWaves) {
		t.Fatalf("expected healthy wave unaffected by cycle: got %+v, want %+v", cycRes.Waves, wantHealthyWaves)
	}
	wantCycles := [][]string{{"GoCodeAlone/cycle-a", "GoCodeAlone/cycle-b"}}
	if !reflect.DeepEqual(cycRes.Cycles, wantCycles) {
		t.Fatalf("Cycles = %+v, want %+v", cycRes.Cycles, wantCycles)
	}
	wantBlocked := []string{"GoCodeAlone/after-cycle", "GoCodeAlone/cycle-a", "GoCodeAlone/cycle-b"}
	if !reflect.DeepEqual(cycRes.BlockedByCycles, wantBlocked) {
		t.Fatalf("BlockedByCycles = %v, want %v", cycRes.BlockedByCycles, wantBlocked)
	}
}

func TestScanWorkspace_DefaultBranchStrictnessMalformedAndIncompleteSurfacing(t *testing.T) {
	requireGit(t)
	ws := t.TempDir()

	// 1. Scratch feature-branch only repo (no origin default, no main/master) -> MUST NOT fall back to HEAD!
	scratchDir := filepath.Join(ws, "scratch-only")
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit(scratchDir, "init", "-q", "-b", "feature/scratch")
	runGit(scratchDir, "config", "user.email", "t@example.com")
	runGit(scratchDir, "config", "user.name", "T")
	runGit(scratchDir, "remote", "add", "origin", "https://github.com/GoCodeAlone/scratch-only.git")
	if err := os.WriteFile(filepath.Join(scratchDir, "go.mod"), []byte("module github.com/GoCodeAlone/scratch-only\nrequire github.com/GoCodeAlone/workflow v0.93.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(scratchDir, "add", ".")
	runGit(scratchDir, "commit", "-q", "-m", "scratch")

	// 2. Local-only main (no origin/main fetched) -> scanned as incomplete/unverified default branch.
	localMainDir := filepath.Join(ws, "local-main-only")
	if err := os.MkdirAll(localMainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(localMainDir, "init", "-q", "-b", "main")
	runGit(localMainDir, "config", "user.email", "t@example.com")
	runGit(localMainDir, "config", "user.name", "T")
	runGit(localMainDir, "remote", "add", "origin", "https://github.com/GoCodeAlone/local-main-only.git")
	if err := os.WriteFile(filepath.Join(localMainDir, "go.mod"), []byte("module github.com/GoCodeAlone/local-main-only\nrequire github.com/GoCodeAlone/workflow v0.93.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(localMainDir, "add", ".")
	runGit(localMainDir, "commit", "-q", "-m", "local main")

	// 3. Authoritative origin/main repo with malformed wfctl.yaml -> MUST be marked StatusIncomplete!
	badWfctlDir := filepath.Join(ws, "bad-wfctl")
	initGitRepoWithFiles(t, badWfctlDir, "https://github.com/GoCodeAlone/bad-wfctl.git", map[string]string{
		"wfctl.yaml": "plugins: [\n  unclosed",
	})

	cat, err := ScanWorkspace(ws, ScanOptions{
		Repos: []scanner.Repo{
			{Path: scratchDir, Remote: "https://github.com/GoCodeAlone/scratch-only.git"},
			{Path: localMainDir, Remote: "https://github.com/GoCodeAlone/local-main-only.git"},
			{Path: badWfctlDir, Remote: "https://github.com/GoCodeAlone/bad-wfctl.git"},
		},
	})
	if err != nil {
		t.Fatalf("ScanWorkspace: %v", err)
	}

	if cat.Summary.ReposScanned != 0 || cat.Summary.ReposIncomplete != 3 {
		t.Fatalf("expected all 3 repos incomplete (0 scanned), got %+v (repos=%+v)", cat.Summary, cat.Repos)
	}
	for _, e := range cat.Edges {
		if e.ConsumerRepo == "GoCodeAlone/scratch-only" {
			t.Fatalf("scratch feature-branch HEAD must not emit edges: %+v", e)
		}
	}

	// ReverseDeps & CascadeOrder must explicitly surface incomplete catalog status.
	rev := ReverseDeps(cat, "GoCodeAlone/workflow", QueryOptions{})
	if !rev.CatalogIncomplete || len(rev.IncompleteRepos) != 3 {
		t.Fatalf("ReverseDeps must report CatalogIncomplete with 3 repos, got %+v", rev)
	}
	casc := CascadeOrder(cat, "GoCodeAlone/workflow", QueryOptions{})
	if !casc.CatalogIncomplete || len(casc.IncompleteRepos) != 3 {
		t.Fatalf("CascadeOrder must report CatalogIncomplete with 3 repos, got %+v", casc)
	}
}

// TestQuery_CaseEquivalentProvidersAndShortAliasResolution proves Ada review
// finding #4: case-equivalent provider/consumer IDs unify cleanly without
// dropping transitive consumers, and short "digitalocean" resolves canonically.
func TestQuery_CaseEquivalentProvidersAndShortAliasResolution(t *testing.T) {
	t.Parallel()
	cat := &Catalog{
		Edges: []Edge{
			{ConsumerRepo: "GoCodeAlone/Workflow", ConsumerPath: "go.mod", Provider: "github.com/gocodealone/modular", ProviderRepo: "gocodealone/modular", Version: "v1.13.4", Kind: KindGoModule, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/app-downstream", ConsumerPath: "go.mod", Provider: "github.com/gocodealone/workflow", ProviderRepo: "gocodealone/workflow", Version: "v0.93.0", Kind: KindGoModule, Scope: ScopeRuntime},
			{ConsumerRepo: "GoCodeAlone/do-consumer", ConsumerPath: "wfctl.yaml", Provider: "GoCodeAlone/workflow-plugin-digitalocean", ProviderRepo: "GoCodeAlone/workflow-plugin-digitalocean", Version: "v2.2.0", Kind: KindWfctlPlugin, Scope: ScopeRuntime},
		},
	}
	cat.Normalize()

	rev := ReverseDeps(cat, "GoCodeAlone/modular", QueryOptions{})
	if len(rev.DirectConsumers) != 1 || rev.DirectConsumers[0].Repo != "GoCodeAlone/workflow" {
		t.Fatalf("DirectConsumers = %+v, want [GoCodeAlone/workflow]", rev.DirectConsumers)
	}
	if !reflect.DeepEqual(rev.TransitiveConsumers, []string{"GoCodeAlone/app-downstream"}) {
		t.Fatalf("case-equivalent transitive consumer dropped: got %v, want [GoCodeAlone/app-downstream]", rev.TransitiveConsumers)
	}

	casc := CascadeOrder(cat, "GoCodeAlone/modular", QueryOptions{})
	wantWaves := []CascadeWave{
		{Wave: 1, Repos: []string{"GoCodeAlone/workflow"}},
		{Wave: 2, Repos: []string{"GoCodeAlone/app-downstream"}},
	}
	if !reflect.DeepEqual(casc.Waves, wantWaves) {
		t.Fatalf("case-equivalent CascadeOrder waves = %+v, want %+v", casc.Waves, wantWaves)
	}

	// Short "digitalocean" target must match canonical GoCodeAlone/workflow-plugin-digitalocean.
	doRev := ReverseDeps(cat, "digitalocean", QueryOptions{})
	if len(doRev.DirectConsumers) != 1 || doRev.DirectConsumers[0].Repo != "GoCodeAlone/do-consumer" {
		t.Fatalf("short digitalocean alias failed to match consumer: %+v", doRev)
	}
	if got := ResolveShortProviderRepo("digitalocean"); got != "GoCodeAlone/workflow-plugin-digitalocean" {
		t.Fatalf("ResolveShortProviderRepo(digitalocean) = %q, want GoCodeAlone/workflow-plugin-digitalocean", got)
	}
}
