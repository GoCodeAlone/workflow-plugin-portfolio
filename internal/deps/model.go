// Package deps implements deterministic, default-branch reverse-dependency
// discovery, catalog serialization, and topological cascade queries for the
// GoCodeAlone portfolio.
//
// Design invariants:
//   - Scans read from each repository's resolved default-branch commit tree
//     (git ls-tree / git cat-file) so stale working trees and untracked files
//     never pollute the catalog.
//   - Every edge records exact consumer repo/path, source ref + 40-char commit
//     SHA, provider identity, pinned version/digest, dependency kind, scope,
//     and provenance.
//   - No secrets, credential-bearing URLs, or raw source bodies are emitted.
//   - Missing, unreadable, excluded, or ambiguous repos/manifests are reported
//     explicitly rather than claiming completeness.
package deps

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/catalog"
)

// SchemaVersion is the machine-readable JSON schema version for DEPENDENCIES.json.
const SchemaVersion = 1

// EdgeKind classifies the concrete dependency mechanism captured by an Edge.
type EdgeKind string

const (
	KindGoModule         EdgeKind = "go_module"
	KindGoReplace        EdgeKind = "go_replace"
	KindWfctlPlugin      EdgeKind = "wfctl_plugin"
	KindWfctlLock        EdgeKind = "wfctl_lock"
	KindPluginMinEngine  EdgeKind = "plugin_min_engine"
	KindPluginDependency EdgeKind = "plugin_dependency"
	KindGitHubAction     EdgeKind = "github_action"
	KindCLIPin           EdgeKind = "cli_pin"
	KindOCIImage         EdgeKind = "oci_image"
	KindIaCProvider      EdgeKind = "iac_provider"
	KindIaCStateBackend  EdgeKind = "iac_state_backend"
)

// EdgeScope distinguishes active runtime dependencies from CI/tooling, nested
// submodules, examples, historical artifacts, and unverified dynamic pins.
type EdgeScope string

const (
	ScopeRuntime      EdgeScope = "runtime"
	ScopeToolCI       EdgeScope = "tool_ci"
	ScopeNestedModule EdgeScope = "nested_module"
	ScopeExample      EdgeScope = "example"
	ScopeHistorical   EdgeScope = "historical"
	ScopeUnverified   EdgeScope = "unverified"
)

// RepoStatus records whether a repository was scanned completely, excluded
// (e.g. archived), or incomplete/inaccessible.
type RepoStatus string

const (
	StatusScanned    RepoStatus = "scanned"
	StatusIncomplete RepoStatus = "incomplete"
	StatusExcluded   RepoStatus = "excluded"
)

// IssueSeverity classifies scan/consistency findings.
type IssueSeverity string

const (
	SeverityError   IssueSeverity = "error"
	SeverityWarning IssueSeverity = "warning"
	SeverityInfo    IssueSeverity = "info"
)

// Catalog is the root machine-readable reverse-dependency graph emitted to
// docs/DEPENDENCIES.json.
type Catalog struct {
	SchemaVersion int           `json:"schema_version"`
	SourceMode    string        `json:"source_mode"`
	Repos         []RepoScan    `json:"repos"`
	Edges         []Edge        `json:"edges"`
	Issues        []Issue       `json:"issues,omitempty"`
	Summary       Summary       `json:"summary"`
	Census        CensusSummary `json:"census"`
}

// RepoScan captures scan provenance and completeness for one repository.
// Local absolute filesystem paths are intentionally omitted for privacy.
type RepoScan struct {
	Repo             string     `json:"repo"`
	CensusMember     bool       `json:"census_member,omitempty"`
	CensusRef        string     `json:"census_ref,omitempty"`
	CensusSHA        string     `json:"census_sha,omitempty"`
	Disposition      string     `json:"disposition,omitempty"`
	Visibility       string     `json:"visibility,omitempty"`
	Fork             bool       `json:"fork,omitempty"`
	Status           RepoStatus `json:"status"`
	SourceRef        string     `json:"source_ref,omitempty"`
	SourceSHA        string     `json:"source_sha,omitempty"`
	Archived         bool       `json:"archived,omitempty"`
	Reason           string     `json:"reason,omitempty"`
	ManifestsScanned []string   `json:"manifests_scanned,omitempty"`
}

// Edge is one typed dependency fact from a consumer manifest to an upstream
// provider/module/plugin/artifact.
type Edge struct {
	ConsumerRepo string     `json:"consumer_repo"`
	ConsumerPath string     `json:"consumer_path"`
	SourceRef    string     `json:"source_ref,omitempty"`
	SourceSHA    string     `json:"source_sha,omitempty"`
	Provider     string     `json:"provider"`
	ProviderRepo string     `json:"provider_repo,omitempty"`
	Version      string     `json:"version,omitempty"`
	Digest       string     `json:"digest,omitempty"`
	Kind         EdgeKind   `json:"kind"`
	Scope        EdgeScope  `json:"scope"`
	Provenance   Provenance `json:"provenance"`
}

// Provenance records where and how an Edge was extracted without leaking raw
// file contents or secrets.
type Provenance struct {
	Parser            string `json:"parser"`
	Field             string `json:"field,omitempty"`
	Indirect          bool   `json:"indirect,omitempty"`
	ReplaceTarget     string `json:"replace_target,omitempty"`
	LocalReplace      bool   `json:"local_replace,omitempty"`
	VersionConstraint string `json:"version_constraint,omitempty"`
	Note              string `json:"note,omitempty"`
}

// Issue records an explicit scan gap, ambiguity, or consistency mismatch
// (such as wfctl.yaml vs .wfctl-lock.yaml drift or minEngine mismatch).
type Issue struct {
	Severity     IssueSeverity `json:"severity"`
	Code         string        `json:"code"`
	ConsumerRepo string        `json:"consumer_repo"`
	ConsumerPath string        `json:"consumer_path,omitempty"`
	Message      string        `json:"message"`
}

// Summary holds deterministic aggregate counts for the catalog.
type Summary struct {
	ReposTotal      int            `json:"repos_total"`
	ReposScanned    int            `json:"repos_scanned"`
	ReposIncomplete int            `json:"repos_incomplete"`
	ReposExcluded   int            `json:"repos_excluded"`
	EdgesTotal      int            `json:"edges_total"`
	IssuesTotal     int            `json:"issues_total"`
	ConsumersTotal  int            `json:"consumers_total"`
	ProvidersTotal  int            `json:"providers_total"`
	EdgesByKind     map[string]int `json:"edges_by_kind"`
	EdgesByScope    map[string]int `json:"edges_by_scope"`
}

// Normalize deduplicates and deterministically sorts every slice in Catalog
// and recomputes Summary. Calling Normalize twice produces identical state.
func (c *Catalog) Normalize() {
	if c.SchemaVersion == 0 {
		c.SchemaVersion = SchemaVersion
	}
	if c.SourceMode == "" {
		c.SourceMode = SourceModeDefaultBranch
	}

	// Deduplicate and sort Repos by Repo key.
	repoMap := make(map[string]RepoScan, len(c.Repos))
	for _, r := range c.Repos {
		r.ManifestsScanned = dedupeSortedStrings(r.ManifestsScanned)
		if prev, ok := repoMap[r.Repo]; ok {
			// Prefer scanned over incomplete if duplicate entry appears.
			if prev.Status == StatusScanned && r.Status != StatusScanned {
				continue
			}
		}
		repoMap[r.Repo] = r
	}
	c.Repos = make([]RepoScan, 0, len(repoMap))
	for _, r := range repoMap {
		c.Repos = append(c.Repos, r)
	}
	sort.Slice(c.Repos, func(i, j int) bool {
		return c.Repos[i].Repo < c.Repos[j].Repo
	})

	// Deduplicate and sort Edges deterministically.
	edgeSeen := make(map[string]struct{}, len(c.Edges))
	dedupEdges := make([]Edge, 0, len(c.Edges))
	for _, e := range c.Edges {
		key := edgeDedupKey(e)
		if _, dup := edgeSeen[key]; dup {
			continue
		}
		edgeSeen[key] = struct{}{}
		dedupEdges = append(dedupEdges, e)
	}
	sort.Slice(dedupEdges, func(i, j int) bool {
		return edgeLess(dedupEdges[i], dedupEdges[j])
	})
	c.Edges = dedupEdges

	// Deduplicate and sort Issues deterministically.
	issueSeen := make(map[string]struct{}, len(c.Issues))
	dedupIssues := make([]Issue, 0, len(c.Issues))
	for _, iss := range c.Issues {
		key := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s", iss.Severity, iss.Code, iss.ConsumerRepo, iss.ConsumerPath, iss.Message)
		if _, dup := issueSeen[key]; dup {
			continue
		}
		issueSeen[key] = struct{}{}
		dedupIssues = append(dedupIssues, iss)
	}
	sort.Slice(dedupIssues, func(i, j int) bool {
		a, b := dedupIssues[i], dedupIssues[j]
		if a.ConsumerRepo != b.ConsumerRepo {
			return a.ConsumerRepo < b.ConsumerRepo
		}
		if a.ConsumerPath != b.ConsumerPath {
			return a.ConsumerPath < b.ConsumerPath
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Severity != b.Severity {
			return a.Severity < b.Severity
		}
		return a.Message < b.Message
	})
	c.Issues = dedupIssues

	// Compute deterministic Summary.
	s := Summary{
		ReposTotal:   len(c.Repos),
		EdgesTotal:   len(c.Edges),
		IssuesTotal:  len(c.Issues),
		EdgesByKind:  make(map[string]int),
		EdgesByScope: make(map[string]int),
	}
	for _, r := range c.Repos {
		switch r.Status {
		case StatusScanned:
			s.ReposScanned++
		case StatusIncomplete:
			s.ReposIncomplete++
		case StatusExcluded:
			s.ReposExcluded++
		}
	}
	consumers := make(map[string]struct{})
	providers := make(map[string]struct{})
	for _, e := range c.Edges {
		s.EdgesByKind[string(e.Kind)]++
		s.EdgesByScope[string(e.Scope)]++
		if e.ConsumerRepo != "" {
			consumers[e.ConsumerRepo] = struct{}{}
		}
		if e.ProviderRepo != "" {
			providers[e.ProviderRepo] = struct{}{}
		} else if e.Provider != "" {
			providers[e.Provider] = struct{}{}
		}
	}
	s.ConsumersTotal = len(consumers)
	s.ProvidersTotal = len(providers)
	c.Summary = s
	if c.Census.Status != "complete" || c.Census.Expected == nil {
		c.Census.Status = "unknown"
		c.Census.Scope = "local_only_or_unknown"
		c.Census.Expected = nil
		c.Census.Dispositions = nil
	} else {
		c.Census.Scope = "authenticated_credential_visible"
		c.Census.Dispositions = map[string]int{}
		count := 0
		for _, r := range c.Repos {
			if r.CensusMember {
				count++
				c.Census.Dispositions[r.Disposition]++
			}
		}
		if count != *c.Census.Expected {
			c.Census.Status = "unknown"
			c.Census.Scope = "local_only_or_unknown"
			c.Census.Expected = nil
			c.Census.Dispositions = nil
		}
	}

}

func edgeDedupKey(e Edge) string {
	return strings.Join([]string{
		e.ConsumerRepo,
		e.ConsumerPath,
		e.SourceRef,
		e.SourceSHA,
		e.Provider,
		e.ProviderRepo,
		e.Version,
		e.Digest,
		string(e.Kind),
		string(e.Scope),
		e.Provenance.Parser,
		e.Provenance.Field,
		fmt.Sprintf("%t", e.Provenance.Indirect),
		e.Provenance.ReplaceTarget,
		fmt.Sprintf("%t", e.Provenance.LocalReplace),
		e.Provenance.VersionConstraint,
		e.Provenance.Note,
	}, "\x00")
}

func edgeLess(a, b Edge) bool {
	pairs := [][2]string{
		{a.ConsumerRepo, b.ConsumerRepo},
		{a.ConsumerPath, b.ConsumerPath},
		{string(a.Kind), string(b.Kind)},
		{string(a.Scope), string(b.Scope)},
		{a.Provider, b.Provider},
		{a.ProviderRepo, b.ProviderRepo},
		{a.Version, b.Version},
		{a.Digest, b.Digest},
		{a.Provenance.Field, b.Provenance.Field},
		{a.Provenance.ReplaceTarget, b.Provenance.ReplaceTarget},
		{a.Provenance.VersionConstraint, b.Provenance.VersionConstraint},
		{a.Provenance.Note, b.Provenance.Note},
	}
	for _, p := range pairs {
		if p[0] != p[1] {
			return p[0] < p[1]
		}
	}
	if a.Provenance.Indirect != b.Provenance.Indirect {
		return !a.Provenance.Indirect && b.Provenance.Indirect
	}
	if a.Provenance.LocalReplace != b.Provenance.LocalReplace {
		return !a.Provenance.LocalReplace && b.Provenance.LocalReplace
	}
	return a.SourceSHA < b.SourceSHA
}

func dedupeSortedStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// NormalizeGitHubProviderRepo extracts canonical "owner/repo" when raw refers
// to a GitHub module path, source URL, or owner/repo string. Returns "" for
// non-GitHub references (e.g. stdlib, gopkg.in, arbitrary OCI registries).
func NormalizeGitHubProviderRepo(raw string) string {
	s := SanitizeRef(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "ssh://git@")
	s = strings.TrimPrefix(s, "git@")
	s = strings.Replace(s, "github.com:", "github.com/", 1)
	if strings.HasPrefix(strings.ToLower(s), "github.com/") {
		rest := s[len("github.com/"):]
		parts := strings.Split(rest, "/")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			repo := strings.TrimSuffix(parts[1], ".git")
			return canonicalOrgCasing(parts[0] + "/" + repo)
		}
		return ""
	}
	// Bare owner/repo (no host dot in first segment) — e.g. GitHub Actions
	// `GoCodeAlone/setup-wfctl` or `actions/checkout/subpath`.
	parts := strings.Split(s, "/")
	if len(parts) >= 2 && parts[0] != "" && parts[1] != "" && !strings.Contains(parts[0], ".") && !strings.Contains(parts[0], ":") {
		repo := strings.TrimSuffix(parts[1], ".git")
		return canonicalOrgCasing(parts[0] + "/" + repo)
	}
	return ""
}

// canonicalOrgCasing normalizes well-known organization casing (e.g.
// "gocodealone/workflow" -> "GoCodeAlone/workflow") and lowercases the repo
// segment so case-equivalent references unify consistently.
func canonicalOrgCasing(ownerRepo string) string {
	idx := strings.IndexByte(ownerRepo, '/')
	if idx <= 0 || idx >= len(ownerRepo)-1 {
		return ownerRepo
	}
	owner := ownerRepo[:idx]
	repo := strings.ToLower(ownerRepo[idx+1:])
	if strings.EqualFold(owner, "GoCodeAlone") {
		owner = "GoCodeAlone"
	} else {
		owner = strings.ToLower(owner)
	}
	return owner + "/" + repo
}

// ResolveShortProviderRepo resolves canonical GoCodeAlone plugin/provider
// repositories from short names (e.g. "digitalocean", "workflow-plugin-digitalocean").
// Returns "" for unknown/unverified short names.
func ResolveShortProviderRepo(name string) string {
	clean := strings.ToLower(strings.TrimSpace(name))
	if clean == "" {
		return ""
	}
	clean = strings.TrimPrefix(clean, "iac.provider:")
	if repo, ok := knownIaCProviderRepos[clean]; ok {
		return repo
	}
	if strings.HasPrefix(clean, "workflow-plugin-") {
		return "GoCodeAlone/" + clean
	}
	return ""
}

// SanitizeRef strips embedded credentials (userinfo) and query parameters from
// URL-like strings so secret tokens can never leak into catalog output.
func SanitizeRef(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || u.Scheme == "" || u.Opaque != "" {
			// The original may contain credentials that could not be parsed.
			// Never return unsanitized URL-like input.
			return ""
		}
		u.User = nil
		u.RawQuery = ""
		u.Fragment = ""
		return u.String()
	}
	return s
}

// DeriveRepoIdentity converts a remote URL (or fallback directory name) into
// the canonical portfolio repo key using catalog.NormalizeRepo.
func DeriveRepoIdentity(remote, fallbackName string) string {
	cleanRemote := SanitizeRef(remote)
	if norm := catalog.NormalizeRepo(cleanRemote); norm != "" && strings.Contains(norm, "/") {
		return canonicalOrgCasing(norm)
	}
	return strings.TrimSpace(fallbackName)
}
