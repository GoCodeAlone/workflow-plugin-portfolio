package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/catalog"
	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/deps"
	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/scanner"
	"github.com/GoCodeAlone/workflow-plugin-portfolio/internal/visibility"
)

const depsUsage = `portfolio deps — reverse-dependency catalog scanner & query commands

Usage:
  portfolio --wfctl-cli portfolio deps scan <workspace-root> [--out-json <path>] [--out-md <path>]
  portfolio --wfctl-cli portfolio deps reverse <workspace-root> <target> [query flags]
  portfolio --wfctl-cli portfolio deps cascade <workspace-root> <target> [query flags]

Subcommands:
  deps scan <workspace-root>
      Reconcile the authenticated GitHub organization census against sibling
      default-branch commit trees; unavailable/stale repositories remain incomplete.
      Write docs/DEPENDENCIES.json + docs/DEPENDENCIES.md.
      Pre-write fail-closed: aborts if the workspace repo is not PRIVATE (V7).

  deps reverse <workspace-root> <target>
      Read-only lookup of direct and transitive downstream consumers of <target>.
      Reads docs/DEPENDENCIES.json if present (or --catalog), else scans in-memory.

  deps cascade <workspace-root> <target>
      Read-only wave-by-wave topological cascade order from <target> with
      deterministic cycle detection and reporting (never auto-merges).

Query Flags:
  --catalog <path>       Read persisted DEPENDENCIES.json from this path.
  --json                 Emit machine-readable JSON output.
  --include-examples     Include example/testdata/fixture edges.
  --include-historical   Include legacy/deprecated/historical edges.
  --include-unverified   Include dynamic/unpinned/local-replace edges.
  --kind <kind>          Filter to one or more edge kinds (repeatable).
  --help, -h             Show this usage.
`

type depsScanOptions struct {
	workspaceRoot    string
	outJSON          string
	outMD            string
	visibilityTarget string
	skipVisibility   bool
	repos            []scanner.Repo
	archivedRepos    map[string]bool
	registryMinEng   map[string]string
}

func runDepsCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || isHelp(args[0]) {
		_, _ = fmt.Fprint(stdout, depsUsage)
		return 0
	}
	sub := args[0]
	subArgs := args[1:]
	for _, a := range subArgs {
		if isHelp(a) {
			// Help must not turn a malformed bounded request into success.
			if sub == "scan" && hasBoundedScanOption(subArgs) {
				return refuseBoundedScan(subArgs, stderr)
			}
			_, _ = fmt.Fprint(stdout, depsUsage)
			return 0
		}
	}
	switch sub {
	case "scan":
		return runDepsScanCmd(ctx, subArgs, stdout, stderr)
	case "reverse":
		return runDepsQueryCmd(ctx, "reverse", subArgs, stdout, stderr)
	case "cascade":
		return runDepsQueryCmd(ctx, "cascade", subArgs, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stdout, "unknown deps subcommand %q\n", sub)
		_, _ = fmt.Fprint(stdout, depsUsage)
		return 0
	}
}

func hasBoundedScanOption(args []string) bool {
	// Check before consuming option values. A missing --out-md value, for
	// example, must not swallow --targets and start an ordinary census.
	for _, arg := range args {
		key, _, _ := strings.Cut(arg, "=")
		if key == "--targets" || key == "--out-receipt" {
			return true
		}
	}
	return false
}

func runDepsScanCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if hasBoundedScanOption(args) {
		return refuseBoundedScan(args, stderr)
	}
	var outJSON, outMD string
	var positionals []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--out-json":
			if i+1 >= len(args) {
				_, _ = fmt.Fprintln(stderr, "error: --out-json requires a value")
				return 2
			}
			outJSON = args[i+1]
			i++
		case strings.HasPrefix(a, "--out-json="):
			outJSON = strings.TrimPrefix(a, "--out-json=")
		case a == "--out-md":
			if i+1 >= len(args) {
				_, _ = fmt.Fprintln(stderr, "error: --out-md requires a value")
				return 2
			}
			outMD = args[i+1]
			i++
		case strings.HasPrefix(a, "--out-md="):
			outMD = strings.TrimPrefix(a, "--out-md=")
		default:
			positionals = append(positionals, a)
		}
	}
	if len(positionals) < 1 {
		_, _ = fmt.Fprintln(stderr, "error: deps scan requires a <workspace-root> positional argument")
		_, _ = fmt.Fprint(stderr, depsUsage)
		return 2
	}
	ws := positionals[0]
	opts := depsScanOptions{
		workspaceRoot:    ws,
		outJSON:          outJSON,
		outMD:            outMD,
		visibilityTarget: visibility.DefaultTargetRepo,
	}
	return runDepsScan(ctx, opts, stdout, stderr)
}

// gitOwner is the resolved checkout root, canonical GitHub origin and physical
// directory identity. Matching the repository name alone is not sufficient:
// a nested clone or linked worktree can have the same origin.
type gitOwner struct {
	root, repo string
	info       os.FileInfo
}

// validatePrivateOutputPath checks lexical/symlink containment and the actual
// git owner of the nearest existing ancestor, even for a future target suffix.
// Child repos, linked worktrees and Git metadata must never receive the catalog.
func validatePrivateOutputPath(owner gitOwner, rawTarget string) (string, error) {
	candidate := rawTarget
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(owner.root, candidate)
	}
	cleanTarget := filepath.Clean(candidate)
	rel, err := filepath.Rel(owner.root, cleanTarget)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("output path escapes verified workspace root")
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for _, part := range parts {
		if strings.EqualFold(part, ".git") {
			return "", fmt.Errorf("output path enters Git metadata")
		}
	}
	cur, ancestor := owner.root, owner.root
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		info, lstatErr := os.Lstat(cur)
		if os.IsNotExist(lstatErr) {
			break
		}
		if lstatErr != nil {
			return "", fmt.Errorf("inspect output path component: %w", lstatErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing to write through symlink component")
		}
		if i == len(parts)-1 {
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("output target is not a regular file")
			}
			break
		}
		if !info.IsDir() {
			return "", fmt.Errorf("output ancestor is not a directory")
		}
		// Reject all nested Git metadata, including malformed or linked worktree
		// .git files, rather than trusting git discovery to fall back to the parent.
		if _, gitErr := os.Lstat(filepath.Join(cur, ".git")); !os.IsNotExist(gitErr) {
			return "", fmt.Errorf("output path enters a nested Git checkout")
		}
		ancestor = cur
	}
	nearest, err := resolveOwningGitRepo(ancestor)
	if err != nil || !os.SameFile(owner.info, nearest.info) || !strings.EqualFold(owner.repo, nearest.repo) {
		return "", fmt.Errorf("output ancestor is not owned by the verified workspace checkout")
	}
	return cleanTarget, nil
}

// gitOwnerCommand avoids process-level Git discovery overrides. The nearest
// checkout, not an inherited GIT_DIR or GIT_WORK_TREE, owns the output path.
func gitOwnerCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	return cmd
}

func resolveOwningGitRepo(dir string) (gitOwner, error) {
	topOut, err := gitOwnerCommand(dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return gitOwner{}, fmt.Errorf("destination is not a Git checkout")
	}
	top, err := filepath.EvalSymlinks(strings.TrimSpace(string(topOut)))
	if err != nil {
		return gitOwner{}, fmt.Errorf("unable to resolve destination checkout root")
	}
	info, err := os.Stat(top)
	if err != nil || !info.IsDir() {
		return gitOwner{}, fmt.Errorf("destination checkout root inaccessible")
	}
	// Git expands insteadOf/pushInsteadOf and explicit pushurl here. Every
	// effective origin destination must be the same canonical repository;
	// checking only the first fetch URL would authorize a public push mirror.
	var repo string
	for _, args := range [][]string{
		{"remote", "get-url", "--all", "origin"},
		{"remote", "get-url", "--push", "--all", "origin"},
	} {
		remOut, err := gitOwnerCommand(top, args...).Output()
		if err != nil {
			return gitOwner{}, fmt.Errorf("destination Git checkout has no verifiable origin remote")
		}
		for _, remote := range strings.Split(strings.TrimSuffix(string(remOut), "\n"), "\n") {
			identity := deps.GitHubCheckoutIdentity(remote)
			if identity == "" || (repo != "" && !strings.EqualFold(repo, identity)) {
				return gitOwner{}, fmt.Errorf("destination fetch/push URLs must identify the same canonical GitHub origin")
			}
			repo = identity
		}
	}
	return gitOwner{root: top, repo: repo, info: info}, nil
}

func runDepsScan(ctx context.Context, opts depsScanOptions, stdout, stderr io.Writer) int {
	ws := opts.workspaceRoot
	rawOutJSON := opts.outJSON
	if rawOutJSON == "" {
		rawOutJSON = filepath.Join("docs", "DEPENDENCIES.json")
	}
	rawOutMD := opts.outMD
	if rawOutMD == "" {
		rawOutMD = filepath.Join("docs", "DEPENDENCIES.md")
	}

	// Even when the caller already performed the remote visibility assertion,
	// prove the supplied root is the canonical checkout and both outputs belong
	// to this exact physical root. skipVisibility is not a path/identity bypass.
	targetRepo := strings.TrimSpace(opts.visibilityTarget)
	owner, err := resolveOwningGitRepo(ws)
	workspaceInfo, statErr := os.Stat(ws)
	if targetRepo == "" || err != nil || statErr != nil || !os.SameFile(owner.info, workspaceInfo) || !strings.EqualFold(owner.repo, targetRepo) {
		_, _ = fmt.Fprintln(stderr, "error: destination must be the exact verified workspace Git checkout (V7 fail-closed, aborting write)")
		return 3
	}
	validateOutputs := func() (string, string, error) {
		j, e := validatePrivateOutputPath(owner, rawOutJSON)
		if e != nil {
			return "", "", e
		}
		m, e := validatePrivateOutputPath(owner, rawOutMD)
		if e != nil {
			return "", "", e
		}
		return j, m, nil
	}
	outJSON, outMD, err := validateOutputs()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: invalid output path (V7 containment, aborting write): %v\n", err)
		return 3
	}
	if !opts.skipVisibility {
		if err := visibility.AssertTargetPrivate(ctx, owner.repo); err != nil {
			_, _ = fmt.Fprintf(stderr, "error: pre-write visibility assert failed (V7 fail-closed, aborting write): %v\n", err)
			return 3
		}
	}

	archived := opts.archivedRepos
	if archived == nil {
		archived = discoverArchivedRepos(filepath.Join(ws, "docs", "PORTFOLIO.md"), stderr)
	}
	regMinEng := opts.registryMinEng
	if regMinEng == nil {
		regMinEng = loadRegistryMinEngineMap(discoverRegistryDir(ws))
	}

	cat, err := deps.ScanWorkspace(ws, deps.ScanOptions{
		Census:            discoverDependencyCensus(ctx, stderr),
		Repos:             opts.repos,
		ArchivedRepos:     archived,
		RegistryMinEngine: regMinEng,
		LogWriter:         stderr,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error: dependency scan %s: %v\n", ws, err)
		return 5
	}

	var jsonBuf bytes.Buffer
	if err := deps.WriteJSON(&jsonBuf, cat); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: encode DEPENDENCIES.json: %v\n", err)
		return 6
	}
	// Recheck both destinations after scanning and immediately before writing.
	// A checkout introduced while inspecting dependencies is not authorized.
	if _, _, err := validateOutputs(); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: output owner changed (V7 aborting write): %v\n", err)
		return 3
	}

	if err := deps.WriteFileAtomic(outJSON, jsonBuf.Bytes(), 0o600); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: write %s: %v\n", outJSON, err)
		return 6
	}

	var mdBuf bytes.Buffer
	if err := deps.WriteMarkdown(&mdBuf, cat); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: render DEPENDENCIES.md: %v\n", err)
		return 7
	}
	if _, err := validatePrivateOutputPath(owner, rawOutMD); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: output owner changed (V7 aborting write): %v\n", err)
		return 3
	}

	if err := deps.WriteFileAtomic(outMD, mdBuf.Bytes(), 0o600); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: write %s: %v\n", outMD, err)
		return 7
	}

	_, _ = fmt.Fprintf(stdout, "deps scan: wrote %s and %s (%d repos: %d scanned, %d incomplete, %d excluded; %d edges; %d issues)\n",
		outJSON, outMD,
		cat.Summary.ReposTotal, cat.Summary.ReposScanned, cat.Summary.ReposIncomplete, cat.Summary.ReposExcluded,
		cat.Summary.EdgesTotal, cat.Summary.IssuesTotal)
	if cat.Census.Status != "complete" || cat.Summary.ReposIncomplete > 0 {
		_, _ = fmt.Fprintln(stdout, "WARNING: dependency catalog is incomplete; inspect census and repository dispositions before release cascades.")
	}
	return 0
}

func runDepsQueryCmd(ctx context.Context, mode string, args []string, stdout, stderr io.Writer) int {
	var catalogPath string
	var asJSON bool
	var qOpts deps.QueryOptions
	var positionals []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--catalog":
			if i+1 >= len(args) {
				_, _ = fmt.Fprintln(stderr, "error: --catalog requires a value")
				return 2
			}
			catalogPath = args[i+1]
			i++
		case strings.HasPrefix(a, "--catalog="):
			catalogPath = strings.TrimPrefix(a, "--catalog=")
		case a == "--json":
			asJSON = true
		case a == "--include-examples":
			qOpts.IncludeExamples = true
		case a == "--include-historical":
			qOpts.IncludeHistorical = true
		case a == "--include-unverified":
			qOpts.IncludeUnverified = true
		case a == "--kind":
			if i+1 >= len(args) {
				_, _ = fmt.Fprintln(stderr, "error: --kind requires a value")
				return 2
			}
			qOpts.Kinds = append(qOpts.Kinds, deps.EdgeKind(args[i+1]))
			i++
		case strings.HasPrefix(a, "--kind="):
			qOpts.Kinds = append(qOpts.Kinds, deps.EdgeKind(strings.TrimPrefix(a, "--kind=")))
		default:
			positionals = append(positionals, a)
		}
	}

	if len(positionals) < 2 {
		_, _ = fmt.Fprintf(stderr, "error: deps %s requires <workspace-root> and <target> arguments\n", mode)
		_, _ = fmt.Fprint(stderr, depsUsage)
		return 2
	}
	ws, target := positionals[0], positionals[1]

	cat, err := loadOrScanDepsCatalog(ctx, ws, catalogPath, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: load dependency catalog: %v\n", err)
		return 8
	}

	switch mode {
	case "reverse":
		res := deps.ReverseDeps(cat, target, qOpts)
		if asJSON {
			data, _ := json.MarshalIndent(res, "", "  ")
			fmt.Fprintln(stdout, string(data))
			return 0
		}
		fmt.Fprintf(stdout, "Reverse dependencies for %s\n", res.Target)
		fmt.Fprintf(stdout, "Direct consumers (%d):\n", len(res.DirectConsumers))
		for _, c := range res.DirectConsumers {
			vers := strings.Join(c.Versions, ", ")
			if vers == "" {
				vers = "-"
			}
			fmt.Fprintf(stdout, "  - %s (versions: %s; paths: %s)\n", c.Repo, vers, strings.Join(c.Paths, ", "))
		}
		if len(res.TransitiveConsumers) > 0 {
			fmt.Fprintf(stdout, "Transitive consumers (%d):\n", len(res.TransitiveConsumers))
			for _, r := range res.TransitiveConsumers {
				fmt.Fprintf(stdout, "  - %s\n", r)
			}
		}
		if res.FilteredOutEdges > 0 {
			_, _ = fmt.Fprintf(stdout, "Filtered out %d non-default-scope edge(s) (use --include-examples/--include-historical/--include-unverified to inspect).\n", res.FilteredOutEdges)
		}
		writeDependencyCensus(stdout, res.Census, res.CatalogIncomplete, res.IncompleteRepos)
		return 0

	case "cascade":
		res := deps.CascadeOrder(cat, target, qOpts)
		if asJSON {
			data, _ := json.MarshalIndent(res, "", "  ")
			_, _ = fmt.Fprintln(stdout, string(data))
			return 0
		}
		_, _ = fmt.Fprintf(stdout, "Cascade order for %s (%d downstream repo(s))\n", res.Target, res.TotalDownstream)
		for _, w := range res.Waves {
			_, _ = fmt.Fprintf(stdout, "  Wave %d: %s\n", w.Wave, strings.Join(w.Repos, ", "))
		}
		if len(res.Cycles) > 0 {
			_, _ = fmt.Fprintf(stdout, "Cycles detected (%d) — manual ordering required (never auto-merge):\n", len(res.Cycles))
			for _, cyc := range res.Cycles {
				_, _ = fmt.Fprintf(stdout, "  - %s\n", strings.Join(cyc, " <-> "))
			}
		}
		if len(res.BlockedByCycles) > 0 {
			_, _ = fmt.Fprintf(stdout, "Blocked by cycles (%d): %s\n", len(res.BlockedByCycles), strings.Join(res.BlockedByCycles, ", "))
		}
		if res.FilteredOutEdges > 0 {
			_, _ = fmt.Fprintf(stdout, "Filtered out %d non-default-scope edge(s).\n", res.FilteredOutEdges)
		}
		writeDependencyCensus(stdout, res.Census, res.CatalogIncomplete, res.IncompleteRepos)
		return 0
	default:
		return 2
	}
}

func readCatalogFile(path string) (*deps.Catalog, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("catalog path %q is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(info, fi) {
		return nil, fmt.Errorf("catalog path %q changed or is not a regular file", path)
	}
	return deps.ReadJSON(f)
}

func loadOrScanDepsCatalog(ctx context.Context, ws, explicitCatalogPath string, stderr io.Writer) (*deps.Catalog, error) {
	if explicitCatalogPath != "" {
		return readCatalogFile(explicitCatalogPath)
	}
	defaultPath := filepath.Join(ws, "docs", "DEPENDENCIES.json")
	if _, err := os.Lstat(defaultPath); err == nil {
		return readCatalogFile(defaultPath)
	}
	// Read-only fallback: scan workspace in-memory without writing any files.
	return deps.ScanWorkspace(ws, deps.ScanOptions{
		Census:            discoverDependencyCensus(ctx, stderr),
		ArchivedRepos:     discoverArchivedRepos(filepath.Join(ws, "docs", "PORTFOLIO.md"), stderr),
		RegistryMinEngine: loadRegistryMinEngineMap(discoverRegistryDir(ws)),
		LogWriter:         stderr,
	})
}

// The portfolio scope is the existing private workspace's organization.
// No raw gh output is emitted if the credential or census is unavailable.
func discoverDependencyCensus(ctx context.Context, stderr io.Writer) *scanner.OrgCensus {
	org, _, _ := strings.Cut(visibility.DefaultTargetRepo, "/")
	census, err := scanner.ListOrgRepos(ctx, org)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "WARNING: authenticated organization census unavailable; local hints cannot establish current coverage.")
		return nil
	}
	return &census
}

func writeDependencyCensus(w io.Writer, census deps.CensusSummary, catalogIncomplete bool, incomplete []string) {
	if census.Status != "complete" || census.Expected == nil {
		_, _ = fmt.Fprintln(w, "WARNING: organization census unknown; local hints or older catalogs are not proof of current coverage.")
	} else {
		_, _ = fmt.Fprintf(w, "Organization census snapshot: %d credential-visible repositories (not a live refresh).\n", *census.Expected)
	}
	if catalogIncomplete {
		_, _ = fmt.Fprintf(w, "WARNING: catalog is incomplete (%d incomplete repo(s): %s). Missing dependencies may exist.\n", len(incomplete), strings.Join(incomplete, ", "))
	}
}

func discoverArchivedRepos(portfolioPath string, stderr io.Writer) map[string]bool {
	projects := parseExistingCatalog(portfolioPath, stderr)
	archived := make(map[string]bool)
	for _, p := range projects {
		status := strings.ToLower(strings.TrimSpace(p.Status))
		if status == "archived" || strings.HasPrefix(status, "archived ") || strings.HasPrefix(status, "archived—") || strings.HasPrefix(status, "archived-") || strings.HasPrefix(status, "archived:") {
			archived[p.Repo] = true
		}
	}
	return archived
}

func loadRegistryMinEngineMap(registryDir string) map[string]string {
	if registryDir == "" {
		return nil
	}
	out := make(map[string]string)
	for _, sub := range []string{filepath.Join(registryDir, "plugins"), registryDir} {
		entries, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			manifestPath := filepath.Join(sub, e.Name(), "manifest.json")
			entry, err := scanner.LoadRegistryEntry(manifestPath)
			if err != nil || entry.MinEngineVersion == "" {
				continue
			}
			repoKey := catalog.NormalizeRepo("GoCodeAlone/" + e.Name())
			out[repoKey] = entry.MinEngineVersion
			if !strings.HasPrefix(e.Name(), "workflow-plugin-") {
				out["GoCodeAlone/workflow-plugin-"+e.Name()] = entry.MinEngineVersion
			}
		}
	}
	return out
}
