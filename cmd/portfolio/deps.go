package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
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
      Scan sibling repositories from their resolved default-branch commit trees
      and write docs/DEPENDENCIES.json + docs/DEPENDENCIES.md.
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
			_, _ = fmt.Fprint(stdout, depsUsage)
			return 0
		}
	}
	switch sub {
	case "scan":
		return runDepsScanCmd(ctx, subArgs, stdout, stderr)
	case "reverse":
		return runDepsQueryCmd("reverse", subArgs, stdout, stderr)
	case "cascade":
		return runDepsQueryCmd("cascade", subArgs, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stdout, "unknown deps subcommand %q\n", sub)
		_, _ = fmt.Fprint(stdout, depsUsage)
		return 0
	}
}

func runDepsScanCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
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

func runDepsScan(ctx context.Context, opts depsScanOptions, stdout, stderr io.Writer) int {
	// V7: fail-closed pre-write visibility assert before writing private catalog files.
	if !opts.skipVisibility {
		if err := visibility.AssertTargetPrivate(ctx, opts.visibilityTarget); err != nil {
			fmt.Fprintf(stderr, "error: pre-write visibility assert failed (V7 fail-closed, aborting write): %v\n", err)
			return 3
		}
	}

	ws := opts.workspaceRoot
	outJSON := opts.outJSON
	if outJSON == "" {
		outJSON = filepath.Join(ws, "docs", "DEPENDENCIES.json")
	}
	outMD := opts.outMD
	if outMD == "" {
		outMD = filepath.Join(ws, "docs", "DEPENDENCIES.md")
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
		Repos:             opts.repos,
		ArchivedRepos:     archived,
		RegistryMinEngine: regMinEng,
		LogWriter:         stderr,
	})
	if err != nil {
		fmt.Fprintf(stderr, "error: dependency scan %s: %v\n", ws, err)
		return 5
	}

	var jsonBuf bytes.Buffer
	if err := deps.WriteJSON(&jsonBuf, cat); err != nil {
		fmt.Fprintf(stderr, "error: encode DEPENDENCIES.json: %v\n", err)
		return 6
	}
	if err := deps.WriteFileAtomic(outJSON, jsonBuf.Bytes(), 0o644); err != nil {
		fmt.Fprintf(stderr, "error: write %s: %v\n", outJSON, err)
		return 6
	}

	var mdBuf bytes.Buffer
	if err := deps.WriteMarkdown(&mdBuf, cat); err != nil {
		fmt.Fprintf(stderr, "error: render DEPENDENCIES.md: %v\n", err)
		return 7
	}
	if err := deps.WriteFileAtomic(outMD, mdBuf.Bytes(), 0o644); err != nil {
		fmt.Fprintf(stderr, "error: write %s: %v\n", outMD, err)
		return 7
	}

	fmt.Fprintf(stdout, "deps scan: wrote %s and %s (%d repos: %d scanned, %d incomplete, %d excluded; %d edges; %d issues)\n",
		outJSON, outMD,
		cat.Summary.ReposTotal, cat.Summary.ReposScanned, cat.Summary.ReposIncomplete, cat.Summary.ReposExcluded,
		cat.Summary.EdgesTotal, cat.Summary.IssuesTotal)
	return 0
}

func runDepsQueryCmd(mode string, args []string, stdout, stderr io.Writer) int {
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

	cat, err := loadOrScanDepsCatalog(ws, catalogPath, stderr)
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
			fmt.Fprintf(stdout, "Filtered out %d non-default-scope edge(s) (use --include-examples/--include-historical/--include-unverified to inspect).\n", res.FilteredOutEdges)
		}
		return 0

	case "cascade":
		res := deps.CascadeOrder(cat, target, qOpts)
		if asJSON {
			data, _ := json.MarshalIndent(res, "", "  ")
			fmt.Fprintln(stdout, string(data))
			return 0
		}
		fmt.Fprintf(stdout, "Cascade order for %s (%d downstream repo(s))\n", res.Target, res.TotalDownstream)
		for _, w := range res.Waves {
			fmt.Fprintf(stdout, "  Wave %d: %s\n", w.Wave, strings.Join(w.Repos, ", "))
		}
		if len(res.Cycles) > 0 {
			fmt.Fprintf(stdout, "Cycles detected (%d) — manual ordering required (never auto-merge):\n", len(res.Cycles))
			for _, cyc := range res.Cycles {
				fmt.Fprintf(stdout, "  - %s\n", strings.Join(cyc, " <-> "))
			}
		}
		if len(res.BlockedByCycles) > 0 {
			fmt.Fprintf(stdout, "Blocked by cycles (%d): %s\n", len(res.BlockedByCycles), strings.Join(res.BlockedByCycles, ", "))
		}
		if res.FilteredOutEdges > 0 {
			fmt.Fprintf(stdout, "Filtered out %d non-default-scope edge(s).\n", res.FilteredOutEdges)
		}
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

func loadOrScanDepsCatalog(ws, explicitCatalogPath string, stderr io.Writer) (*deps.Catalog, error) {
	if explicitCatalogPath != "" {
		return readCatalogFile(explicitCatalogPath)
	}
	defaultPath := filepath.Join(ws, "docs", "DEPENDENCIES.json")
	if _, err := os.Lstat(defaultPath); err == nil {
		return readCatalogFile(defaultPath)
	}
	// Read-only fallback: scan workspace in-memory without writing any files.
	return deps.ScanWorkspace(ws, deps.ScanOptions{
		ArchivedRepos:     discoverArchivedRepos(filepath.Join(ws, "docs", "PORTFOLIO.md"), stderr),
		RegistryMinEngine: loadRegistryMinEngineMap(discoverRegistryDir(ws)),
		LogWriter:         stderr,
	})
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
