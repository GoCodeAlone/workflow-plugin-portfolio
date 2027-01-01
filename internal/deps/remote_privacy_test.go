package deps

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/scanner"
)

func TestCensusDoesNotAssignForeignPushCheckoutToGitHub(t *testing.T) {
	requireGit(t)
	ws := t.TempDir()
	dir := filepath.Join(ws, "mixed")
	sha := initGitRepoWithFiles(t, dir, "https://github.com/AcmeLab/mixed.git", map[string]string{"go.mod": "module example.invalid/mixed\nrequire github.com/GoCodeAlone/workflow v0.93.0\n"})
	if out, err := exec.Command("git", "-C", dir, "config", "remote.origin.pushurl", "https://example.invalid/AcmeLab/mixed.git").CombinedOutput(); err != nil {
		t.Fatalf("synthetic push fixture: %v %s", err, out)
	}
	census := scanner.OrgCensus{Organization: "AcmeLab", Expected: 1, Repos: []scanner.OrgRepo{
		{Name: "AcmeLab/mixed", Visibility: "PRIVATE", DefaultBranch: "main", DefaultSHA: sha},
	}}
	cat, err := ScanWorkspace(ws, ScanOptions{Census: &census})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Edges) != 0 || cat.Census.Dispositions["missing"] != 1 || !ReverseDeps(cat, "workflow", QueryOptions{}).CatalogIncomplete {
		t.Fatal("unverified checkout incorrectly supplied known-provider census source")
	}
	public := DeriveRepoIdentity("https://github.com/AcmeLab/shared.git", "shared")
	foreign := DeriveRepoIdentity("https://example.invalid/AcmeLab/shared.git", "shared")
	if public == foreign || !strings.HasPrefix(foreign, "local://") {
		t.Fatal("foreign provider aliased into GitHub graph")
	}
}
