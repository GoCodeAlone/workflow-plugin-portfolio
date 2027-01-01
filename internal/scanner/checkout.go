package scanner

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/catalog"
)

// CheckoutGitCommand avoids process-level Git discovery overrides. The nearest
// checkout, not an inherited GIT_DIR or GIT_WORK_TREE, owns the output path.
func CheckoutGitCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	return cmd
}

// ResolveGitHubOrigin checks every effective fetch and push destination.
func ResolveGitHubOrigin(dir string) (string, error) {
	var identity string
	for _, args := range [][]string{
		{"remote", "get-url", "--all", "origin"},
		{"remote", "get-url", "--push", "--all", "origin"},
	} {
		out, err := CheckoutGitCommand(dir, args...).Output()
		if err != nil {
			return "", fmt.Errorf("checkout has no verifiable origin")
		}
		for _, raw := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
			name := catalog.GitHubRemoteIdentity(raw)
			if name == "" || (identity != "" && !strings.EqualFold(identity, name)) {
				return "", fmt.Errorf("checkout fetch/push destinations do not identify the same GitHub repository")
			}
			identity = name
		}
	}
	return identity, nil
}
