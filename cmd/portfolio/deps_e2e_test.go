package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/deps"
)

func makeFixtureGitRepoWithFiles(t *testing.T, dir, remoteURL string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if remoteURL != "" {
		run("remote", "add", "origin", remoteURL)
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
	run("commit", "-q", "-m", "fixture commit")
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	run("update-ref", "refs/remotes/origin/main", strings.TrimSpace(string(out)))
}

func TestDepsScan_FailClosedV7VisibilityGuard(t *testing.T) {
	hasGitE2E(t)
	ws := t.TempDir()
	var stdout, stderr bytes.Buffer

	// 1. Empty visibility target must ALWAYS fail closed (exit 3) and write no files.
	code := runDepsScan(t.Context(), depsScanOptions{
		workspaceRoot:    ws,
		visibilityTarget: "",
		skipVisibility:   false,
	}, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("expected fail-closed exit 3 for empty visibility target, got %d; stderr:\n%s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(ws, "docs", "DEPENDENCIES.json")); !os.IsNotExist(err) {
		t.Fatalf("DEPENDENCIES.json must not be written when V7 fails")
	}

	// 2. Destination workspace belonging to a DIFFERENT (public) git checkout must fail closed!
	pubRepo := filepath.Join(t.TempDir(), "public-repo")
	makeFixtureGitRepoWithFiles(t, pubRepo, "https://github.com/GoCodeAlone/workflow.git", map[string]string{"README.md": "pub"})
	stderr.Reset()
	code = runDepsScan(t.Context(), depsScanOptions{
		workspaceRoot:    pubRepo,
		visibilityTarget: "GoCodeAlone/workspace",
		skipVisibility:   false,
	}, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("expected exit 3 when destination git repo != private target, got %d; stderr:\n%s", code, stderr.String())
	}

	// 3. Explicit --out-json / --out-md escaping workspace root into another public checkout must fail closed!
	escapeTarget := filepath.Join(pubRepo, "leaked.json")
	stderr.Reset()
	code = runDepsScan(t.Context(), depsScanOptions{
		workspaceRoot:    ws,
		outJSON:          escapeTarget,
		visibilityTarget: "GoCodeAlone/workspace",
		skipVisibility:   true,
	}, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("expected exit 3 for escaping --out-json path, got %d; stderr:\n%s", code, stderr.String())
	}
	if _, err := os.Stat(escapeTarget); !os.IsNotExist(err) {
		t.Fatalf("escaping output file must not be created")
	}

	// 4. Symlink inside workspace docs pointing outside workspace must fail closed!
	if err := os.MkdirAll(filepath.Join(ws, "docs"), 0o750); err != nil {
		t.Fatal(err)
	}
	symPath := filepath.Join(ws, "docs", "symlink-out.json")
	if err := os.Symlink(escapeTarget, symPath); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	code = runDepsScan(t.Context(), depsScanOptions{
		workspaceRoot:    ws,
		outJSON:          symPath,
		visibilityTarget: "GoCodeAlone/workspace",
		skipVisibility:   true,
	}, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("expected exit 3 for symlink output path, got %d; stderr:\n%s", code, stderr.String())
	}
	if _, err := os.Stat(escapeTarget); !os.IsNotExist(err) {
		t.Fatalf("symlink escape target must not be written")
	}
}

func TestDepsE2E_ScanReverseCascadeAndRegistryMinEngine(t *testing.T) {
	hasGitE2E(t)
	ws := t.TempDir()
	makeFixtureGitRepoWithFiles(t, ws, "https://github.com/GoCodeAlone/workspace.git", map[string]string{"README.md": "synthetic workspace"})

	// Seed sibling workflow-registry declaring minEngineVersion for digitalocean.
	regDO := filepath.Join(ws, "workflow-registry", "plugins", "workflow-plugin-digitalocean")
	if err := os.MkdirAll(regDO, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(regDO, "manifest.json"), []byte(`{"name":"workflow-plugin-digitalocean","minEngineVersion":"0.86.1","private":false}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Repo 1: workflow-plugin-digitalocean depends on workflow.
	makeFixtureGitRepoWithFiles(t, filepath.Join(ws, "workflow-plugin-digitalocean"), "https://github.com/GoCodeAlone/workflow-plugin-digitalocean.git", map[string]string{
		"go.mod":      "module github.com/GoCodeAlone/workflow-plugin-digitalocean\n\nrequire github.com/GoCodeAlone/workflow v0.93.0\n",
		"plugin.json": `{"name":"workflow-plugin-digitalocean","version":"2.2.0","minEngineVersion":"0.86.1"}`,
	})

	// Repo 2: workflow-dnd pins old wfctl v0.14.2 while consuming digitalocean.
	makeFixtureGitRepoWithFiles(t, filepath.Join(ws, "workflow-dnd"), "https://github.com/GoCodeAlone/workflow-dnd.git", map[string]string{
		"wfctl.yaml": "version: 1\nplugins:\n  - name: workflow-plugin-digitalocean\n    version: v2.2.0\n    source: github.com/GoCodeAlone/workflow-plugin-digitalocean\n",
		".github/workflows/deploy.yml": `name: Deploy
jobs:
  deploy:
    runs-on: ubuntu-latest
    steps:
      - uses: GoCodeAlone/setup-wfctl@v1
        with:
          version: v0.14.2
`,
		"infra.yaml": "modules:\n  - name: do\n    type: iac.provider\n    config:\n      provider: digitalocean\n",
	})

	// Repo 3: archived repo listed in PORTFOLIO.md as archived.
	makeFixtureGitRepoWithFiles(t, filepath.Join(ws, "legacy-archived"), "https://github.com/GoCodeAlone/legacy-archived.git", map[string]string{
		"go.mod": "module github.com/GoCodeAlone/legacy-archived\nrequire github.com/GoCodeAlone/workflow v0.1.0\n",
	})

	docsDir := filepath.Join(ws, "docs")
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	portfolioSeed := `# Portfolio Catalog

## GoCodeAlone/legacy-archived

- category: other

status:
  archived — superseded
`
	if err := os.WriteFile(filepath.Join(docsDir, "PORTFOLIO.md"), []byte(portfolioSeed), 0o644); err != nil {
		t.Fatal(err)
	}

	// Exercise the actual CLI gh transport with an isolated synthetic census.
	// No test makes a request using an operator's real GitHub credential.
	type fixtureNode struct {
		Name       string `json:"nameWithOwner"`
		Visibility string `json:"visibility"`
		Archived   bool   `json:"isArchived"`
		Fork       bool   `json:"isFork"`
		Empty      bool   `json:"isEmpty"`
		Default    any    `json:"defaultBranchRef"`
	}
	var nodes []fixtureNode
	for _, name := range []string{"workflow-plugin-digitalocean", "workflow-dnd", "legacy-archived", "workspace"} {
		dir := filepath.Join(ws, name)
		if name == "workspace" {
			dir = ws
		}
		out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, fixtureNode{Name: "GoCodeAlone/" + name, Visibility: "PRIVATE", Archived: name == "legacy-archived", Default: map[string]any{"name": "main", "target": map[string]string{"__typename": "Commit", "oid": strings.TrimSpace(string(out))}}})
	}
	response, err := json.Marshal(map[string]any{"data": map[string]any{"organization": map[string]any{"login": "GoCodeAlone", "repositories": map[string]any{"totalCount": len(nodes), "pageInfo": map[string]any{"hasNextPage": false, "endCursor": "end"}, "nodes": nodes}}}})
	if err != nil {
		t.Fatal(err)
	}
	fakeBin := t.TempDir()
	responsePath := filepath.Join(fakeBin, "census.json")
	if err = os.WriteFile(responsePath, response, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(fakeBin, "gh"), []byte("#!/bin/sh\nif [ \"$1\" = api ] && [ \"$2\" = graphql ]; then cat \"$PORTFOLIO_TEST_CENSUS\"; else exit 1; fi\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PORTFOLIO_TEST_CENSUS", responsePath)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// 1. Read-only query works BEFORE DEPENDENCIES.json exists (in-memory scan, zero writes).
	var qOut, qErr bytes.Buffer
	if code := dispatch([]string{"--wfctl-cli", "portfolio", "deps", "reverse", ws, "workflow", "--json"}, &qOut, &qErr); code != 0 {
		t.Fatalf("in-memory deps reverse exit %d; stderr:\n%s", code, qErr.String())
	}
	var initial deps.ReverseResult
	if err := json.Unmarshal(qOut.Bytes(), &initial); err != nil || initial.Census.Status != "complete" || initial.CatalogIncomplete {
		t.Fatalf("in-memory census missing or incomplete: %+v %v", initial, err)
	}
	if _, err := os.Stat(filepath.Join(docsDir, "DEPENDENCIES.json")); !os.IsNotExist(err) {
		t.Fatalf("read-only deps reverse must NOT write DEPENDENCIES.json")
	}

	// 2. Run deps scan (V7 bypassed for tempdir fixture).
	var sOut, sErr bytes.Buffer
	if code := runDepsScan(t.Context(), depsScanOptions{
		workspaceRoot:    ws,
		visibilityTarget: "GoCodeAlone/workspace",
		skipVisibility:   true,
	}, &sOut, &sErr); code != 0 {
		t.Fatalf("deps scan exit %d; stderr:\n%s", code, sErr.String())
	}

	jsonBytes, err := os.ReadFile(filepath.Join(docsDir, "DEPENDENCIES.json"))
	if err != nil {
		t.Fatalf("read DEPENDENCIES.json: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(docsDir, "DEPENDENCIES.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("DEPENDENCIES.json must have private 0600 permissions, got %v (err=%v)", fi.Mode().Perm(), err)
	}
	mdBytes, err := os.ReadFile(filepath.Join(docsDir, "DEPENDENCIES.md"))
	if err != nil {
		t.Fatalf("read DEPENDENCIES.md: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(docsDir, "DEPENDENCIES.md")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("DEPENDENCIES.md must have private 0600 permissions, got %v (err=%v)", fi.Mode().Perm(), err)
	}

	cat, err := deps.ReadJSON(bytes.NewReader(jsonBytes))
	if err != nil {
		t.Fatalf("parse DEPENDENCIES.json: %v", err)
	}
	if cat.Census.Status != "complete" || cat.Census.Expected == nil || *cat.Census.Expected != 4 || cat.Summary.ReposExcluded != 1 || cat.Summary.ReposScanned != 3 {
		t.Fatalf("expected 3 scanned + 1 archived excluded, got %+v", cat.Summary)
	}
	foundMinEngineMismatch := false
	for _, iss := range cat.Issues {
		if iss.Code == "min_engine_mismatch" && iss.ConsumerRepo == "GoCodeAlone/workflow-dnd" {
			foundMinEngineMismatch = true
		}
	}
	if !foundMinEngineMismatch {
		t.Fatalf("expected min_engine_mismatch issue for workflow-dnd, got %+v", cat.Issues)
	}
	if !strings.Contains(string(mdBytes), "GoCodeAlone/workflow-plugin-digitalocean") {
		t.Fatalf("DEPENDENCIES.md missing provider index:\n%s", string(mdBytes))
	}

	// 3. Query cascade via CLI against persisted DEPENDENCIES.json.
	var cOut, cErr bytes.Buffer
	if code := dispatch([]string{"--wfctl-cli", "portfolio", "deps", "cascade", ws, "GoCodeAlone/workflow", "--json"}, &cOut, &cErr); code != 0 {
		t.Fatalf("deps cascade exit %d; stderr:\n%s", code, cErr.String())
	}
	var casc deps.CascadeResult
	if err := json.Unmarshal(cOut.Bytes(), &casc); err != nil {
		t.Fatalf("unmarshal cascade JSON: %v\n%s", err, cOut.String())
	}
	if casc.Census.Status != "complete" || casc.CatalogIncomplete || len(casc.Waves) != 2 || casc.Waves[0].Repos[0] != "GoCodeAlone/workflow-plugin-digitalocean" || casc.Waves[1].Repos[0] != "GoCodeAlone/workflow-dnd" {
		t.Fatalf("unexpected cascade waves: %+v", casc.Waves)
	}

	// 4. Help output includes deps subcommands.
	var hOut bytes.Buffer
	if code := dispatch([]string{"--wfctl-cli", "portfolio", "deps", "--help"}, &hOut, &sErr); code != 0 {
		t.Fatalf("deps --help exit %d", code)
	}
	for _, want := range []string{"deps scan", "deps reverse", "deps cascade"} {
		if !strings.Contains(hOut.String(), want) {
			t.Errorf("deps help missing %q", want)
		}
	}

	// 5. Reject non-regular --catalog path (directory).
	var badOut, badErr bytes.Buffer
	if code := dispatch([]string{"--wfctl-cli", "portfolio", "deps", "reverse", ws, "workflow", "--catalog", docsDir}, &badOut, &badErr); code == 0 {
		t.Fatalf("expected non-zero exit when --catalog points to a directory")
	}

	// 6. Integrated `portfolio scan --deps` writes both PORTFOLIO.md and DEPENDENCIES.* while preserving curated status.
	taxPath := filepath.Join(ws, "taxonomy.yaml")
	writeFixtureTaxonomy(t, taxPath)
	var comboOut, comboErr bytes.Buffer
	if code := runScan(t.Context(), scanOptions{
		workspaceRoot:    ws,
		taxonomyPath:     taxPath,
		workflowVersion:  "test",
		visibilityTarget: "GoCodeAlone/workspace",
		skipVisibility:   true,
		includeDeps:      true,
	}, &comboOut, &comboErr); code != 0 {
		t.Fatalf("portfolio scan --deps exit %d; stderr:\n%s", code, comboErr.String())
	}
	portBody, err := os.ReadFile(filepath.Join(docsDir, "PORTFOLIO.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(portBody), "archived — superseded") {
		t.Fatalf("curated status lost during scan --deps")
	}
}

func TestDepsOfflineCensusIsUnknown(t *testing.T) {
	ws := t.TempDir()
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, mode := range []string{"reverse", "cascade"} {
		var out, diag bytes.Buffer
		if code := dispatch([]string{"--wfctl-cli", "portfolio", "deps", mode, ws, "workflow", "--json"}, &out, &diag); code != 0 {
			t.Fatalf("offline query exit: %d %s", code, diag.String())
		}
		var result struct {
			Incomplete bool               `json:"catalog_incomplete"`
			Census     deps.CensusSummary `json:"census"`
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || !result.Incomplete || result.Census.Status != "unknown" {
			t.Fatalf("false completion: %+v %v", result, err)
		}
		out.Reset()
		if code := dispatch([]string{"--wfctl-cli", "portfolio", "deps", mode, ws, "workflow"}, &out, &diag); code != 0 || !strings.Contains(out.String(), "organization census unknown") {
			t.Fatalf("missing warning %d %s", code, out.String())
		}
	}
}

func TestDepsV7RejectsNestedRepositoryOutput(t *testing.T) {
	hasGitE2E(t)
	ws := t.TempDir()
	makeFixtureGitRepoWithFiles(t, ws, "https://github.com/GoCodeAlone/workspace.git", map[string]string{"README.md": "synthetic private repo"})
	child := filepath.Join(ws, "public-child")
	makeFixtureGitRepoWithFiles(t, child, "https://github.com/GoCodeAlone/public-child.git", map[string]string{"README.md": "synthetic public repo"})
	sameOrigin := filepath.Join(ws, "same-origin-child")
	makeFixtureGitRepoWithFiles(t, sameOrigin, "https://github.com/GoCodeAlone/workspace.git", map[string]string{"README.md": "synthetic same origin child"})
	worktree := filepath.Join(ws, "linked-child")
	if out, err := exec.Command("git", "-C", ws, "worktree", "add", "--detach", worktree, "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("create synthetic worktree: %s: %v", out, err)
	}
	bare := filepath.Join(ws, "bare-child")
	if out, err := exec.Command("git", "init", "--bare", "-q", bare).CombinedOutput(); err != nil {
		t.Fatalf("create synthetic bare checkout: %s: %v", out, err)
	}
	if err := os.Symlink(child, filepath.Join(ws, "alias")); err != nil {
		t.Fatal(err)
	}

	fakeBin := t.TempDir()
	gh := `#!/bin/sh
if [ "$1" = repo ] && [ "$2" = view ] && [ "$3" = github.com/GoCodeAlone/workspace ]; then printf '%s\n' '{"visibility":"PRIVATE","nameWithOwner":"GoCodeAlone/workspace"}'; else exit 1; fi
`
	if err := os.WriteFile(filepath.Join(fakeBin, "gh"), []byte(gh), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cases := []struct{ name, json, md string }{
		{"json future path", "public-child/not-yet/docs/deps.json", "docs/deps.md"},
		{"markdown future path", "docs/deps.json", "public-child/not-yet/docs/deps.md"},
		{"nested Git metadata", "public-child/.git/private.json", "docs/deps.md"},
		{"workspace Git metadata", ".git/private.json", "docs/deps.md"},
		{"same-origin nested clone", "same-origin-child/docs/future.json", "docs/deps.md"},
		{"linked nested worktree", "docs/deps.json", "linked-child/docs/future.md"},
		{"bare nested repo", "bare-child/docs/future.json", "docs/deps.md"},
		{"symlink parent", "alias/docs/future.json", "docs/deps.md"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, diag bytes.Buffer
			code := runDepsScan(t.Context(), depsScanOptions{workspaceRoot: ws, outJSON: tc.json, outMD: tc.md, visibilityTarget: "GoCodeAlone/workspace"}, &out, &diag)
			if code != 3 {
				t.Errorf("expected prewrite V7 rejection, got %d (%s)", code, diag.String())
			}
			for _, name := range []string{tc.json, tc.md} {
				if _, err := os.Lstat(filepath.Join(ws, name)); !os.IsNotExist(err) {
					t.Errorf("output was written despite denied destination: %s", name)
				}
			}
		})
	}
	// A root subdirectory is not the verified checkout; even an internal
	// caller which already did visibility verification cannot bypass custody.
	if err := os.MkdirAll(filepath.Join(ws, "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	if code := runDepsScan(t.Context(), depsScanOptions{workspaceRoot: filepath.Join(ws, "docs"), visibilityTarget: "GoCodeAlone/workspace", skipVisibility: true}, &out, &diag); code != 3 {
		t.Fatalf("non-root workspace accepted: %d", code)
	}
	if code := runDepsScan(t.Context(), depsScanOptions{workspaceRoot: ws, visibilityTarget: "GoCodeAlone/workspace", outJSON: "docs/valid/deps.json", outMD: "docs/valid/deps.md"}, &out, &diag); code != 0 {
		t.Fatalf("valid owner refused: %d %s", code, diag.String())
	}
	for _, name := range []string{"docs/valid/deps.json", "docs/valid/deps.md"} {
		info, err := os.Stat(filepath.Join(ws, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("valid fixture output not private: %v %v", info, err)
		}
	}

}

func TestDepsV7RejectsNonGitHubOriginWithMatchingTail(t *testing.T) {
	hasGitE2E(t)
	ws := t.TempDir()
	makeFixtureGitRepoWithFiles(t, ws, "https://example.invalid/GoCodeAlone/workspace.git", map[string]string{"README.md": "synthetic impostor"})
	var out, diag bytes.Buffer
	if code := runDepsScan(t.Context(), depsScanOptions{workspaceRoot: ws, visibilityTarget: "GoCodeAlone/workspace", skipVisibility: true}, &out, &diag); code != 3 {
		t.Fatalf("foreign origin accepted: %d", code)
	}
	if _, err := os.Stat(filepath.Join(ws, "docs", "DEPENDENCIES.json")); !os.IsNotExist(err) {
		t.Fatalf("foreign origin wrote output")
	}
}

// Both effective fetch and push URLs identify the checked-out private repository.
func TestDepsV7RejectsUnexpectedOriginDestinations(t *testing.T) {
	hasGitE2E(t)
	for _, tc := range []struct {
		name, key string
		urls      []string
		want      int
	}{
		{"foreign push", "remote.origin.pushurl", []string{"https://github.com/GoCodeAlone/public-child.git"}, 3},
		{"mixed push", "remote.origin.pushurl", []string{"git@github.com:GoCodeAlone/workspace.git", "https://github.com/GoCodeAlone/public-child.git"}, 3},
		{"external push", "remote.origin.pushurl", []string{"https://example.invalid/GoCodeAlone/workspace.git"}, 3},
		{"mixed fetch", "remote.origin.url", []string{"https://github.com/GoCodeAlone/public-child.git"}, 3},
		{"same repo push aliases", "remote.origin.pushurl", []string{"git@github.com:GoCodeAlone/workspace.git", "https://github.com/gocodealone/WORKSPACE"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := t.TempDir()
			makeFixtureGitRepoWithFiles(t, ws, "https://github.com/GoCodeAlone/workspace.git", map[string]string{"README.md": "synthetic fixture"})
			for _, raw := range tc.urls {
				if out, err := exec.Command("git", "-C", ws, "config", "--add", tc.key, raw).CombinedOutput(); err != nil {
					t.Fatalf("configure synthetic destination: %s: %v", out, err)
				}
			}
			fakeBin := t.TempDir()
			// Census is intentionally unavailable; no actual remote access.
			if err := os.WriteFile(filepath.Join(fakeBin, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
			var out, diag bytes.Buffer
			code := runDepsScan(t.Context(), depsScanOptions{workspaceRoot: ws, visibilityTarget: "GoCodeAlone/workspace", skipVisibility: true}, &out, &diag)
			if code != tc.want {
				t.Errorf("destination authorization: got %d want %d: %s", code, tc.want, diag.String())
			}
			for _, file := range []string{"DEPENDENCIES.json", "DEPENDENCIES.md"} {
				_, err := os.Stat(filepath.Join(ws, "docs", file))
				if tc.want == 3 && !os.IsNotExist(err) {
					t.Errorf("denied destination received %s", file)
				}
				if tc.want == 0 && err != nil {
					t.Errorf("valid destination missing %s", file)
				}
			}
		})
	}
}
