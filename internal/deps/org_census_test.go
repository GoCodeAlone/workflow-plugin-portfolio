package deps

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/scanner"
)

func TestCensusReconcilesExactDefaultTrees(t *testing.T) {
	requireGit(t)
	ws := t.TempDir()
	local := func(name string) string {
		return initGitRepoWithFiles(t, filepath.Join(ws, name), "https://github.com/GoCodeAlone/"+name+".git", map[string]string{"go.mod": "module example.com/" + name + "\nrequire github.com/GoCodeAlone/workflow v0.93.0\n"})
	}
	good := local("good")
	local("stale")
	local("unlisted")
	census := scanner.OrgCensus{Organization: "GoCodeAlone", Expected: 5, Repos: []scanner.OrgRepo{
		{Name: "GoCodeAlone/good", Visibility: "PRIVATE", DefaultBranch: "main", DefaultSHA: good},
		{Name: "GoCodeAlone/stale", Visibility: "PRIVATE", DefaultBranch: "main", DefaultSHA: strings.Repeat("a", 40)},
		{Name: "GoCodeAlone/missing", Visibility: "PRIVATE", DefaultBranch: "main", DefaultSHA: strings.Repeat("b", 40)},
		{Name: "GoCodeAlone/archived", Visibility: "PUBLIC", Archived: true},
		{Name: "GoCodeAlone/empty", Visibility: "PUBLIC", Empty: true},
	}}
	cat, err := ScanWorkspace(ws, ScanOptions{Census: &census})
	if err != nil {
		t.Fatal(err)
	}
	if cat.Census.Status != "complete" || cat.Census.Expected == nil || *cat.Census.Expected != 5 || cat.Summary.ReposScanned != 1 || cat.Summary.ReposIncomplete != 3 || cat.Summary.ReposExcluded != 2 || len(cat.Edges) != 1 || cat.Edges[0].ConsumerRepo != "GoCodeAlone/good" || cat.Edges[0].SourceSHA != good {
		t.Fatalf("incorrect reconciliation: %+v", cat)
	}
	ds := cat.Census.Dispositions
	if ds["scanned"] != 1 || ds["stale"] != 1 || ds["missing"] != 1 || ds["archived"] != 1 || ds["empty"] != 1 {
		t.Fatalf("dispositions %v", ds)
	}
	if !ReverseDeps(cat, "workflow", QueryOptions{}).CatalogIncomplete || !CascadeOrder(cat, "workflow", QueryOptions{}).CatalogIncomplete {
		t.Fatal("missing completeness warning")
	}
	var md bytes.Buffer
	if err = WriteMarkdown(&md, cat); err != nil || !strings.Contains(md.String(), "stale") || !strings.Contains(md.String(), "credential-visible") {
		t.Fatalf("missing markdown census: %v", err)
	}
}
func TestCensusUnknownEvenWithNoLocalRepos(t *testing.T) {
	cat, err := ScanWorkspace(t.TempDir(), ScanOptions{Repos: []scanner.Repo{}})
	if err != nil {
		t.Fatal(err)
	}
	if cat.Census.Status != "unknown" || !ReverseDeps(cat, "workflow", QueryOptions{}).CatalogIncomplete || !CascadeOrder(cat, "workflow", QueryOptions{}).CatalogIncomplete {
		t.Fatalf("unknown census silently complete: %+v", cat)
	}
	var md bytes.Buffer
	if err = WriteMarkdown(&md, cat); err != nil || !strings.Contains(md.String(), "WARNING") {
		t.Fatalf("unknown census not rendered: %v", err)
	}
}

func TestCensusUsesRemoteNamedDefaultNotOriginHEAD(t *testing.T) {
	requireGit(t)
	ws := t.TempDir()
	path := filepath.Join(ws, "renamed-default")
	main := initGitRepoWithFiles(t, path, "https://github.com/GoCodeAlone/renamed-default.git", map[string]string{"go.mod": "module example.com/a\nrequire github.com/GoCodeAlone/workflow v0.93.0\n"})
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", path}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	git("checkout", "-qb", "trunk")
	git("commit", "--allow-empty", "-qm", "trunk default")
	sha := git("rev-parse", "HEAD")
	git("update-ref", "refs/remotes/origin/trunk", sha)
	git("checkout", "-q", "main")
	if sha == main {
		t.Fatal("fixture default commit not distinct")
	}
	census := scanner.OrgCensus{Organization: "GoCodeAlone", Expected: 2, Repos: []scanner.OrgRepo{{Name: "GoCodeAlone/renamed-default", Visibility: "PRIVATE", DefaultBranch: "trunk", DefaultSHA: sha, Fork: true}, {Name: "GoCodeAlone/unknown-default", Visibility: "PRIVATE"}}}
	cat, err := ScanWorkspace(ws, ScanOptions{Census: &census})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Edges) != 1 || cat.Edges[0].SourceRef != "refs/heads/trunk" || cat.Edges[0].SourceSHA != sha || cat.Census.Dispositions["no-default"] != 1 {
		t.Fatalf("incorrect verified ref: %+v", cat)
	}
}

func TestCensusLocalCanonicalIdentityCaseAndAmbiguousClones(t *testing.T) {
	requireGit(t)
	ws := t.TempDir()
	sha := initGitRepoWithFiles(t, filepath.Join(ws, "one"), "https://github.com/gocodealone/MixedRepo.git", map[string]string{"go.mod": "module example.com/a\nrequire github.com/GoCodeAlone/workflow v0.93.0\n"})
	census := scanner.OrgCensus{Organization: "GoCodeAlone", Expected: 1, Repos: []scanner.OrgRepo{{Name: "GoCodeAlone/MIXEDREPO", Visibility: "PRIVATE", DefaultBranch: "main", DefaultSHA: sha}}}
	cat, err := ScanWorkspace(ws, ScanOptions{Census: &census})
	if err != nil || len(cat.Edges) != 1 || cat.Edges[0].ConsumerRepo != "GoCodeAlone/mixedrepo" {
		t.Fatalf("case-equivalent clone not matched: %+v %v", cat, err)
	}
	initGitRepoWithFiles(t, filepath.Join(ws, "two"), "git@github.com:GoCodeAlone/mixedrepo.git", map[string]string{"README.md": "second clone"})
	cat, err = ScanWorkspace(ws, ScanOptions{Census: &census})
	if err != nil || len(cat.Edges) != 0 || cat.Census.Dispositions["ambiguous"] != 1 {
		t.Fatalf("ambiguous clone was not refused: %+v %v", cat, err)
	}
}
