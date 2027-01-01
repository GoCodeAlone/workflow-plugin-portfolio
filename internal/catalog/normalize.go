package catalog

import "strings"

// NormalizeRepo accepts known GitHub URL forms and legacy owner/name keys.
// It never strips an arbitrary provider host down to a GitHub-style key.
func NormalizeRepo(remote string) string {
	value := strings.TrimSpace(remote)
	if strings.HasPrefix(value, "local://") {
		if ValidCatalogRepoKey(value) {
			return value
		}
		return ""
	}
	if strings.Contains(value, "://") || strings.Contains(value, "@") {
		return GitHubRemoteIdentity(value)
	}
	if strings.HasPrefix(value, "github.com/") {
		return GitHubRemoteIdentity("https://" + value)
	}
	value = strings.TrimSuffix(value, ".git")
	if strings.Contains(value, "/") && !ValidGitHubRepoName(value) {
		return ""
	}
	return value
}
