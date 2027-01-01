package deps

import (
	"os"
	"os/exec"
	"strings"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/catalog"
	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/scanner"
)

// CensusSummary reports a credential-visible inventory, not a proof of access
// to every private repository. Unknown is the default for old catalogs and
// local-only/offline scans. Dispositions count census members only.
type CensusSummary struct {
	Organization string         `json:"organization,omitempty"`
	Status       string         `json:"status"`
	Scope        string         `json:"scope"`
	Expected     *int           `json:"expected,omitempty"`
	Dispositions map[string]int `json:"dispositions,omitempty"`
}

type censusTarget struct {
	repo          scanner.Repo
	key, ref, sha string
	entry         scanner.OrgRepo
}

// GitHubCheckoutIdentity accepts actual github.com remotes, not arbitrary
// provider-like strings or a matching directory name. Never emit the URL.
func GitHubCheckoutIdentity(remote string) string {
	return canonicalOrgCasing(catalog.GitHubRemoteIdentity(remote))
}

func localGit(repoPath string, args ...string) *exec.Cmd {
	cmd := scanner.CheckoutGitCommand(repoPath, args...)
	cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0")
	return cmd
}

// Match the named branch from the live census, not origin/HEAD or a guess.
// A local branch can supply the identical object when its commit matches the
// independent remote SHA; a stale or missing ref cannot supply other content.
func matchCensusDefault(repoPath, branch, sha string) (string, bool) {
	ref := "refs/heads/" + branch
	if localGit(repoPath, "check-ref-format", ref).Run() != nil {
		return "", false
	}
	for _, local := range []string{"refs/remotes/origin/" + branch, ref} {
		out, err := localGit(repoPath, "rev-parse", "--verify", "--quiet", local+"^{commit}").Output()
		if err == nil && strings.TrimSpace(string(out)) == sha {
			return ref, true
		}
	}
	return "", false
}

func reconcileCensus(repos []scanner.Repo, census *scanner.OrgCensus, cat *Catalog) []censusTarget {
	expected := census.Expected
	cat.Census = CensusSummary{Organization: census.Organization, Status: "complete", Scope: "authenticated_credential_visible", Expected: &expected}
	local := map[string][]scanner.Repo{}
	for _, r := range repos {
		key := canonicalOrgCasing(r.GitHubName())
		if key == "" {
			key = catalog.LocalCheckoutName(r.Path)
		}
		local[key] = append(local[key], r)
	}
	add := func(e scanner.OrgRepo, key string, status RepoStatus, disposition, reason string) {
		row := RepoScan{Repo: key, Status: status, Archived: e.Archived, Reason: reason, Disposition: disposition, CensusMember: e.Name != "", Visibility: e.Visibility, Fork: e.Fork}
		if e.DefaultBranch != "" {
			row.CensusRef = "refs/heads/" + e.DefaultBranch
			row.CensusSHA = e.DefaultSHA
		}
		cat.Repos = append(cat.Repos, row)
	}
	var targets []censusTarget
	for _, e := range census.Repos {
		key := canonicalOrgCasing(e.Name)
		matches := local[key]
		delete(local, key)
		switch {
		case e.Archived:
			add(e, key, StatusExcluded, "archived", "archived repository excluded from active scan")
		case e.Empty:
			add(e, key, StatusExcluded, "empty", "empty repository has no dependency source")
		case e.DefaultBranch == "" || e.DefaultSHA == "":
			add(e, key, StatusIncomplete, "no-default", "default branch or commit unavailable in census")
		case len(matches) == 0:
			add(e, key, StatusIncomplete, "missing", "no canonical local checkout for census member")
		case len(matches) > 1:
			add(e, key, StatusIncomplete, "ambiguous", "multiple local checkouts claim the same canonical origin")
		default:
			r := matches[0]
			if _, err := os.Stat(r.Path); err != nil {
				add(e, key, StatusIncomplete, "inaccessible", "local checkout unavailable")
				continue
			}
			if ref, ok := matchCensusDefault(r.Path, e.DefaultBranch, e.DefaultSHA); ok {
				targets = append(targets, censusTarget{repo: r, key: key, ref: ref, sha: e.DefaultSHA, entry: e})
			} else {
				add(e, key, StatusIncomplete, "stale", "local named default branch does not match census commit; no tree scanned")
			}
		}
	}
	for key := range local {
		if strings.HasPrefix(strings.ToLower(key), strings.ToLower(census.Organization)+"/") {
			add(scanner.OrgRepo{}, key, StatusIncomplete, "unlisted", "local organization checkout absent from credential-visible census (inaccessible or no longer in organization)")
		} else {
			add(scanner.OrgRepo{}, key, StatusExcluded, "external", "local checkout is outside credential-visible organization census")
		}
	}
	return targets
}
