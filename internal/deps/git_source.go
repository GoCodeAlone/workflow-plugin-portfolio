package deps

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/catalog"
	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/scanner"
)

const (
	// SourceModeDefaultBranch reads manifests strictly from each repository's
	// resolved default-branch commit tree (never dirty working trees).
	SourceModeDefaultBranch = "default-branch"

	// maxManifestBytes bounds any single manifest blob read during scanning.
	maxManifestBytes = 2 * 1024 * 1024
)

// TreeEntry is one regular blob discovered inside a repository tree.
type TreeEntry struct {
	Path string
	OID  string
	Size int64
}

// RepoSource abstracts git tree inspection so default-branch scanning uses real
// git subprocesses in production while allowing tests to inject missing or
// inaccessible repositories cleanly.
type RepoSource interface {
	ResolveDefaultBranch(repoPath string) (ref, sha string, authoritative bool, err error)
	ListBlobs(repoPath, sha string) ([]TreeEntry, error)
	ReadBlob(repoPath, oid string, maxBytes int64) ([]byte, error)
}

// GitDefaultBranchSource implements RepoSource via real `git` subprocesses.
type GitDefaultBranchSource struct{}

// ResolveDefaultBranch resolves the repository's default branch commit SHA.
//
// Authoritative remote default refs (authoritative == true):
//  1. refs/remotes/origin/HEAD (symbolic ref)
//  2. refs/remotes/origin/main
//  3. refs/remotes/origin/master
//
// Cached local fallback refs (authoritative == false — caller marks repo incomplete):
//  4. refs/heads/main
//  5. refs/heads/master
//
// Arbitrary HEAD (such as a checked-out scratch or feature branch) is NEVER
// accepted as an authoritative default branch.
func (GitDefaultBranchSource) ResolveDefaultBranch(repoPath string) (string, string, bool, error) {
	if _, err := os.Stat(repoPath); err != nil {
		if os.IsNotExist(err) {
			return "", "", false, fmt.Errorf("repository directory not found")
		}
		if os.IsPermission(err) {
			return "", "", false, fmt.Errorf("repository directory permission denied")
		}
		return "", "", false, fmt.Errorf("repository directory inaccessible")
	}
	var remoteCandidates []string
	if out, err := localGit(repoPath, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD").Output(); err == nil {
		if sym := strings.TrimSpace(string(out)); sym != "" {
			remoteCandidates = append(remoteCandidates, sym)
		}
	}
	remoteCandidates = append(remoteCandidates,
		"refs/remotes/origin/main",
		"refs/remotes/origin/master",
	)
	for _, ref := range remoteCandidates {
		out, err := localGit(repoPath, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Output()
		if err == nil {
			sha := strings.TrimSpace(string(out))
			if sha != "" {
				return ref, sha, true, nil
			}
		}
	}
	for _, ref := range []string{"refs/heads/main", "refs/heads/master"} {
		out, err := localGit(repoPath, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Output()
		if err == nil {
			sha := strings.TrimSpace(string(out))
			if sha != "" {
				return ref, sha, false, nil
			}
		}
	}
	return "", "", false, fmt.Errorf("no default branch ref found (expected origin/HEAD, origin/main, origin/master, main, or master)")
}

// ListBlobs lists all regular blob entries in commit sha via `git ls-tree -r -z -l`.
// Symlinks (mode 120000) and submodules/gitlinks (mode 160000) are skipped.
func (GitDefaultBranchSource) ListBlobs(repoPath, sha string) ([]TreeEntry, error) {
	out, err := localGit(repoPath, "ls-tree", "-r", "-z", "-l", sha).Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-tree %s: %w", sha, err)
	}
	var entries []TreeEntry
	for _, rec := range bytes.Split(out, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		tab := bytes.IndexByte(rec, '\t')
		if tab < 0 {
			continue
		}
		meta := strings.Fields(string(rec[:tab]))
		relPath := string(rec[tab+1:])
		if len(meta) < 4 {
			continue
		}
		mode, objType, oid, sizeStr := meta[0], meta[1], meta[2], meta[3]
		if objType != "blob" || (mode != "100644" && mode != "100755") {
			// Skip symlinks (120000), gitlinks (160000), trees, etc.
			continue
		}
		size, _ := strconv.ParseInt(sizeStr, 10, 64)
		entries = append(entries, TreeEntry{
			Path: relPath,
			OID:  oid,
			Size: size,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})
	return entries, nil
}

// ReadBlob reads a git blob object bounded by maxBytes.
func (GitDefaultBranchSource) ReadBlob(repoPath, oid string, maxBytes int64) ([]byte, error) {
	cmd := localGit(repoPath, "cat-file", "blob", oid)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, maxBytes+1))
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if waitErr != nil {
		return nil, waitErr
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("blob %s exceeds maximum size %d bytes", oid, maxBytes)
	}
	return data, nil
}

// ScanOptions configures a deterministic workspace dependency scan.
type ScanOptions struct {
	// Census is the complete authenticated visible-organization inventory when available.
	// Nil leaves local-only hints, with explicitly unknown organization coverage.
	Census *scanner.OrgCensus

	// Repos overrides workspace repo discovery when non-nil (useful for tests
	// or when caller already ran scanner.WalkRepos).
	Repos []scanner.Repo

	// Source defaults to GitDefaultBranchSource when nil.
	Source RepoSource

	// ArchivedRepos marks canonical repo keys (e.g. "GoCodeAlone/old-repo")
	// that should be explicitly recorded as excluded/archived rather than scanned.
	ArchivedRepos map[string]bool

	// RegistryMinEngine maps canonical provider repo ("GoCodeAlone/workflow-plugin-...")
	// to its registry-declared minEngineVersion for cross-checking consumers.
	RegistryMinEngine map[string]string

	// LogWriter receives diagnostic warnings (defaults to io.Discard).
	LogWriter io.Writer
}

// ScanWorkspace scans all discovered repositories under workspaceRoot from
// their resolved default-branch trees and returns a normalized Catalog.
func ScanWorkspace(workspaceRoot string, opts ScanOptions) (*Catalog, error) {
	logw := opts.LogWriter
	if logw == nil {
		logw = io.Discard
	}
	src := opts.Source
	if src == nil {
		src = GitDefaultBranchSource{}
	}

	repos := opts.Repos
	if repos == nil {
		var err error
		repos, err = scanner.WalkRepos(workspaceRoot, logw)
		if err != nil {
			return nil, fmt.Errorf("walk workspace repos: %w", err)
		}
	}

	cat := &Catalog{
		SchemaVersion: SchemaVersion,
		SourceMode:    SourceModeDefaultBranch,
	}

	targets := make([]censusTarget, 0, len(repos))
	if opts.Census != nil {
		targets = reconcileCensus(repos, opts.Census, cat)
	} else {
		for _, r := range repos {
			key := canonicalOrgCasing(r.GitHubName())
			if key == "" {
				key = catalog.LocalCheckoutName(r.Path)
			}
			targets = append(targets, censusTarget{repo: r, key: key})
		}
	}
	for _, target := range targets {
		r, repoKey := target.repo, target.key
		if opts.Census == nil && (opts.ArchivedRepos[repoKey] || opts.ArchivedRepos[strings.ToLower(repoKey)]) {
			cat.Repos = append(cat.Repos, RepoScan{Repo: repoKey, Status: StatusExcluded, Archived: true, Reason: "archived repository excluded from active dependency scan"})
			continue
		}
		ref, sha, authoritative, err := target.ref, target.sha, true, error(nil)
		if opts.Census == nil {
			ref, sha, authoritative, err = src.ResolveDefaultBranch(r.Path)
		}

		if err != nil {
			cat.Repos = append(cat.Repos, RepoScan{
				Repo:   repoKey,
				Status: StatusIncomplete,
				Reason: fmt.Sprintf("unable to resolve default branch: %v", err),
			})
			cat.Issues = append(cat.Issues, Issue{
				Severity:     SeverityWarning,
				Code:         "scan_incomplete",
				ConsumerRepo: repoKey,
				Message:      fmt.Sprintf("unable to resolve default branch commit: %v", err),
			})
			continue
		}

		blobs, err := src.ListBlobs(r.Path, sha)
		if err != nil {
			cat.Repos = append(cat.Repos, RepoScan{
				Repo:      repoKey,
				Status:    StatusIncomplete,
				SourceRef: ref,
				SourceSHA: sha,
				Reason:    fmt.Sprintf("unable to list commit tree: %v", err),
			})
			cat.Issues = append(cat.Issues, Issue{
				Severity:     SeverityWarning,
				Code:         "scan_incomplete",
				ConsumerRepo: repoKey,
				Message:      fmt.Sprintf("unable to list commit tree %s: %v", sha, err),
			})
			continue
		}

		repoScan := RepoScan{
			Repo:      repoKey,
			Status:    StatusScanned,
			SourceRef: ref,
			SourceSHA: sha,
		}
		if !authoritative {
			repoScan.Status = StatusIncomplete
			repoScan.Reason = fmt.Sprintf("remote default branch ref unavailable; scanned local fallback %s", ref)
			cat.Issues = append(cat.Issues, Issue{
				Severity:     SeverityWarning,
				Code:         "unverified_default_branch",
				ConsumerRepo: repoKey,
				Message:      fmt.Sprintf("remote default ref unavailable; scanned local fallback %s at %s", ref, sha),
			})
		}
		var repoEdges []Edge
		wfctlManifests := make(map[string]*ParsedWfctlManifest) // dir -> parsed
		wfctlLocks := make(map[string]*ParsedWfctlLockfile)     // dir -> parsed

		// A Chart.yaml identifies a Helm chart in this exact commit tree.
		// Its templates are source inputs, not raw manifests. Report the gap
		// before reading any template body or trying the generic YAML parser.
		helmDirs := helmTemplateDirs(blobs)
		for _, entry := range blobs {
			if isExcludedRepoPath(entry.Path) {
				continue
			}
			if isHelmTemplate(entry.Path, helmDirs) {
				cat.Issues = append(cat.Issues, Issue{
					Severity:     SeverityWarning,
					Code:         "helm_template_unrendered",
					ConsumerRepo: repoKey,
					ConsumerPath: entry.Path,
					Message:      "Helm template not rendered; dependency edges may be missing",
				})
				repoScan.Status = StatusIncomplete
				if repoScan.Reason == "" {
					repoScan.Reason = "one or more Helm templates were not rendered"
				}
				continue
			}
			kind := classifyManifestFile(entry.Path)
			if kind == "" {
				continue
			}
			if entry.Size > maxManifestBytes {
				cat.Issues = append(cat.Issues, Issue{
					Severity:     SeverityWarning,
					Code:         "manifest_oversized",
					ConsumerRepo: repoKey,
					ConsumerPath: entry.Path,
					Message:      fmt.Sprintf("skipped oversized manifest (%d bytes > %d limit)", entry.Size, maxManifestBytes),
				})
				repoScan.Status = StatusIncomplete
				if repoScan.Reason == "" {
					repoScan.Reason = "one or more manifests exceeded size limit"
				}
				continue
			}
			data, readErr := src.ReadBlob(r.Path, entry.OID, maxManifestBytes)
			if readErr != nil {
				cat.Issues = append(cat.Issues, Issue{
					Severity:     SeverityWarning,
					Code:         "manifest_read_error",
					ConsumerRepo: repoKey,
					ConsumerPath: entry.Path,
					Message:      fmt.Sprintf("failed reading blob: %v", readErr),
				})
				repoScan.Status = StatusIncomplete
				if repoScan.Reason == "" {
					repoScan.Reason = "one or more manifests could not be read"
				}
				continue
			}

			repoScan.ManifestsScanned = append(repoScan.ManifestsScanned, entry.Path)

			var edges []Edge
			var issues []Issue
			switch kind {
			case "go.mod":
				edges, issues = ParseGoMod(repoKey, entry.Path, ref, sha, data)
			case "wfctl.yaml":
				var parsed *ParsedWfctlManifest
				edges, issues, parsed = ParseWfctlManifest(repoKey, entry.Path, ref, sha, data)
				if parsed != nil {
					wfctlManifests[path.Dir(entry.Path)] = parsed
				}
			case ".wfctl-lock.yaml":
				var parsed *ParsedWfctlLockfile
				edges, issues, parsed = ParseWfctlLockfile(repoKey, entry.Path, ref, sha, data)
				if parsed != nil {
					wfctlLocks[path.Dir(entry.Path)] = parsed
				}
			case "plugin.json":
				edges, issues, _ = ParsePluginJSON(repoKey, entry.Path, ref, sha, data)
			case "workflow-version":
				edges, issues = ParseWorkflowVersionFile(repoKey, entry.Path, ref, sha, data)
			case "github-workflow":
				edges, issues = ParseGitHubWorkflow(repoKey, entry.Path, ref, sha, data)
			case "dockerfile":
				edges, issues = ParseDockerfile(repoKey, entry.Path, ref, sha, data)
			case "iac-manifest":
				edges, issues = ParseIaCManifest(repoKey, entry.Path, ref, sha, data)
			}
			repoEdges = append(repoEdges, edges...)
			for _, iss := range issues {
				if iss.Severity == SeverityError {
					repoScan.Status = StatusIncomplete
					if repoScan.Reason == "" {
						repoScan.Reason = "one or more manifests failed to parse"
					}
				}
			}
			cat.Issues = append(cat.Issues, issues...)
		}

		// Cross-check paired wfctl.yaml + .wfctl-lock.yaml in each directory.
		pairDirs := make(map[string]struct{}, len(wfctlManifests)+len(wfctlLocks))
		for d := range wfctlManifests {
			pairDirs[d] = struct{}{}
		}
		for d := range wfctlLocks {
			pairDirs[d] = struct{}{}
		}
		for d := range pairDirs {
			m, l := wfctlManifests[d], wfctlLocks[d]
			if m != nil && l != nil {
				cat.Issues = append(cat.Issues, ReconcileWfctlPair(repoKey, m, l)...)
			} else if m != nil && l == nil && ClassifyScope(m.RelPath, ScopeRuntime) == ScopeRuntime {
				cat.Issues = append(cat.Issues, Issue{
					Severity:     SeverityInfo,
					Code:         "wfctl_lock_missing",
					ConsumerRepo: repoKey,
					ConsumerPath: m.RelPath,
					Message:      fmt.Sprintf("%s has no companion .wfctl-lock.yaml", m.RelPath),
				})
			}
		}

		// Cross-check minEngineVersion vs pinned workflow/wfctl versions.
		cat.Issues = append(cat.Issues, CheckMinEngineMismatches(repoKey, repoEdges, opts.RegistryMinEngine)...)

		cat.Repos = append(cat.Repos, repoScan)
		cat.Edges = append(cat.Edges, repoEdges...)
	}

	if opts.Census != nil {
		members := make(map[string]scanner.OrgRepo, len(targets))
		for _, target := range targets {
			members[target.key] = target.entry
		}
		for i := range cat.Repos {
			r := &cat.Repos[i]
			if entry, ok := members[r.Repo]; ok {
				r.CensusMember = true
				r.CensusRef = "refs/heads/" + entry.DefaultBranch
				r.CensusSHA = entry.DefaultSHA
				r.Visibility = entry.Visibility
				r.Fork = entry.Fork
				if r.Status == StatusScanned {
					r.Disposition = "scanned"
				} else {
					r.Disposition = "inaccessible_or_incomplete"
				}
			}
		}
	}
	cat.Normalize()
	return cat, nil
}

// isExcludedRepoPath excludes vendored, generated, archive, and secret-bearing
// paths from dependency scanning.
func isExcludedRepoPath(relPath string) bool {
	clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(relPath, "\\", "/")), "./")
	lower := strings.ToLower(clean)
	base := path.Base(lower)

	// Never scan secrets, env files, keys, or binary archives.
	if strings.HasPrefix(base, ".env") ||
		strings.HasSuffix(base, ".pem") ||
		strings.HasSuffix(base, ".key") ||
		strings.HasSuffix(base, ".tar.gz") ||
		strings.HasSuffix(base, ".tgz") ||
		strings.HasSuffix(base, ".zip") {
		return true
	}

	for _, seg := range strings.Split(lower, "/") {
		switch seg {
		case "vendor", "node_modules", ".git", "dist", "build", "target", ".worktrees", "_worktrees", "archive", "archives":
			return true
		}
	}
	return false
}

// helmTemplateDirs uses committed chart markers only, not directory names
// that happen to contain "helm" or "templates". Nested charts are independent.
func helmTemplateDirs(blobs []TreeEntry) map[string]struct{} {
	dirs := make(map[string]struct{})
	for _, entry := range blobs {
		if path.Base(entry.Path) == "Chart.yaml" && !isExcludedRepoPath(entry.Path) {
			dirs[path.Join(path.Dir(entry.Path), "templates")] = struct{}{}
		}
	}
	return dirs
}

// isHelmTemplate includes non-YAML files (e.g. _helpers.tpl and NOTES.txt):
// Helm can evaluate those too. Never infer a verified dependency from raw
// template text, even when it happens to be valid YAML before rendering.
func isHelmTemplate(relPath string, dirs map[string]struct{}) bool {
	for dir := path.Dir(relPath); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if _, ok := dirs[dir]; ok {
			return true
		}
	}
	return false
}

// classifyManifestFile selects statically identifiable dependency manifests.
func classifyManifestFile(relPath string) string {
	clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(relPath, "\\", "/")), "./")
	base := path.Base(clean)
	lowerBase := strings.ToLower(base)
	dir := path.Dir(clean)

	switch {
	case base == "go.mod":
		return "go.mod"
	case base == "wfctl.yaml":
		return "wfctl.yaml"
	case base == ".wfctl-lock.yaml":
		return ".wfctl-lock.yaml"
	case base == "plugin.json":
		return "plugin.json"
	case clean == ".github/workflow-version":
		return "workflow-version"
	case (dir == ".github/workflows" || strings.HasSuffix(dir, "/.github/workflows")) &&
		(strings.HasSuffix(lowerBase, ".yml") || strings.HasSuffix(lowerBase, ".yaml")):
		return "github-workflow"
	case lowerBase == "dockerfile" || strings.HasPrefix(lowerBase, "dockerfile.") || strings.HasSuffix(lowerBase, ".dockerfile"):
		return "dockerfile"
	case isIaCOrComposeManifest(clean, lowerBase):
		return "iac-manifest"
	default:
		return ""
	}
}

func isIaCOrComposeManifest(clean, lowerBase string) bool {
	if !strings.HasSuffix(lowerBase, ".yaml") && !strings.HasSuffix(lowerBase, ".yml") {
		return false
	}
	switch lowerBase {
	case "infra.yaml", "infra.yml", "app.yaml", "app.yml", "workflow.yaml", "workflow.yml",
		"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml":
		return true
	}
	if strings.HasPrefix(lowerBase, "docker-compose.") || strings.HasPrefix(lowerBase, "compose.") {
		return true
	}
	lowerDir := strings.ToLower(path.Dir(clean))
	if lowerDir == "infra" || strings.HasPrefix(lowerDir, "infra/") ||
		lowerDir == "deploy" || strings.HasPrefix(lowerDir, "deploy/") {
		return true
	}
	return false
}
