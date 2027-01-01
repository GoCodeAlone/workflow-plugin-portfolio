package catalog

import (
	"encoding/hex"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

// The legacy owner/name key belongs to the supported GitHub adapter.
var githubRepoNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$`)

// ValidGitHubRepoName accepts only concrete known-provider owner/name keys.
func ValidGitHubRepoName(name string) bool {
	if !githubRepoNamePattern.MatchString(name) {
		return false
	}
	owner, repo, _ := strings.Cut(name, "/")
	return len(owner) <= 39 && len(repo) <= 100 && repo != "." && repo != ".."
}

// GitHubRemoteIdentity derives a credential-free known-provider identity
// from an effective Git remote. Query/fragment, ambiguous paths, alternate
// hosts and unsupported transports cannot authorize GitHub enrichment.
func GitHubRemoteIdentity(remote string) string {
	remote = strings.TrimSpace(remote)
	if strings.HasPrefix(remote, "git@github.com:") {
		remote = "ssh://git@github.com/" + strings.TrimPrefix(remote, "git@github.com:")
	}
	u, err := url.Parse(remote)
	if err != nil || !strings.EqualFold(u.Hostname(), "github.com") || u.Port() != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" ||
		u.RawPath != "" || u.Opaque != "" {
		return ""
	}
	switch u.Scheme {
	case "https", "http", "ssh":
	default:
		return ""
	}
	name := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), ".git")
	if !ValidGitHubRepoName(name) {
		return ""
	}
	return name
}

// LocalCheckoutName is a disjoint, deterministic key for a checkout whose
// provider identity is unproved. Hex encoding also distinguishes case-only
// directory names when downstream graph keys are case-insensitive. No
// remote text is retained, and this key cannot be a GitHub owner/name.
func LocalCheckoutName(path string) string {
	return "local://" + hex.EncodeToString([]byte(filepath.Base(path)))
}

// ValidCatalogRepoKey refuses a raw URL or ambiguous provider identity in
// persisted headings. Existing valid GitHub keys remain unchanged.
func ValidCatalogRepoKey(key string) bool {
	if ValidGitHubRepoName(key) {
		return true
	}
	if !strings.HasPrefix(key, "local://") {
		return false
	}
	raw := strings.TrimPrefix(key, "local://")
	decoded, err := hex.DecodeString(raw)
	return err == nil && len(decoded) != 0 && hex.EncodeToString(decoded) == raw
}
