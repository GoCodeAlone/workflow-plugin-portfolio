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
}

func TestDepsScan_FailClosedV7VisibilityGuard(t *testing.T) {
	ws := t.TempDir()
	var stdout, stderr bytes.Buffer
	// Empty visibility target must ALWAYS fail closed (exit 3) and write no files.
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
}

func TestDepsE2E_ScanReverseCascadeAndRegistryMinEngine(t *testing.T) {
	hasGitE2E(t)
	ws := t.TempDir()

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

	// 1. Read-only query works BEFORE DEPENDENCIES.json exists (in-memory scan, zero writes).
	var qOut, qErr bytes.Buffer
	if code := dispatch([]string{"--wfctl-cli", "portfolio", "deps", "reverse", ws, "workflow", "--json"}, &qOut, &qErr); code != 0 {
		t.Fatalf("in-memory deps reverse exit %d; stderr:\n%s", code, qErr.String())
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
	mdBytes, err := os.ReadFile(filepath.Join(docsDir, "DEPENDENCIES.md"))
	if err != nil {
		t.Fatalf("read DEPENDENCIES.md: %v", err)
	}

	cat, err := deps.ReadJSON(bytes.NewReader(jsonBytes))
	if err != nil {
		t.Fatalf("parse DEPENDENCIES.json: %v", err)
	}
	if cat.Summary.ReposExcluded != 1 || cat.Summary.ReposScanned != 2 {
		t.Fatalf("expected 2 scanned + 1 archived excluded, got %+v", cat.Summary)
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
	if len(casc.Waves) != 2 || casc.Waves[0].Repos[0] != "GoCodeAlone/workflow-plugin-digitalocean" || casc.Waves[1].Repos[0] != "GoCodeAlone/workflow-dnd" {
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
