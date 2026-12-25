# Generated Reverse-Dependency Portfolio Catalog — Design & Staged Plan

## Goal

Provide a durable, deterministic reverse-dependency catalog inside `workflow-plugin-portfolio` (`wfctl portfolio deps ...`) so every GoCodeAlone library, engine, plugin, action, CLI, or OCI release can be traced to its exact downstream consumers and ordered for safe release cascades.

## Architectural Alignment

- **Reuse existing primitives:** Extends `wfctl portfolio` (`cmd/portfolio`), reuses `scanner.WalkRepos` (worktree skipping + remote deduplication), `catalog.NormalizeRepo` (canonical `owner/name` identity), `scanner.LoadRegistryEntry` (`minEngineVersion` / visibility), and `visibility.AssertTargetPrivate` (V7 fail-closed private-workspace guard).
- **No separate service or duplicate catalog:** No daemon, database, or general scheduler. Generated artifacts live alongside `docs/PORTFOLIO.md`, `docs/PROJECTS.md`, and `docs/FOLLOWUPS.md` in the private workspace repository.
- **Authenticated census:** `gh api graphql` enumerates the credential-visible GitHub organization with bounded pagination, exact count and unique repository identities. This does not prove access to every private repo. Match canonical local origins and named default refs to the observed SHA; missing, stale, inaccessible, unlisted, archived, empty and external checkouts have explicit dispositions. No automatic fetch/clone. Offline fallback provides local hints only; unknown coverage is explicit in catalog and queries. Persisted catalogs are snapshots, not live queries: regenerate before using them for a release cascade.
- **Default-branch provenance:** Scans read directly from each repository's resolved default-branch commit tree (`git ls-tree` + `git cat-file`), never from dirty working trees, untracked scratch files, or agent guesses. Every edge records exact `source_ref` and 40-character `source_sha`.
- **Fail-closed privacy & completeness:**
  - Pre-write V7 visibility check (`visibility.AssertTargetPrivate`) aborts writes if the target workspace repository is not confirmed `PRIVATE`. Both outputs must have the same canonical checkout root and GitHub origin as the verified workspace, including their nearest existing ancestor when the output path does not yet exist. All effective origin fetch and push URLs must identify the same canonical repository, and the visibility lookup must explicitly verify that repository on github.com. Nested repositories/worktrees, Git metadata and symlink parents are refused.
  - No secrets, credential-bearing URLs, `.env` files, or raw source bodies are emitted; real private workspace outputs are never committed to this public plugin repository.
  - Archived repositories and archive/vendor directories are excluded explicitly and recorded; missing, unreadable, or ambiguous repositories/manifests are surfaced as structured `incomplete` scans and `issues` rather than claiming completeness.
  - Helm chart template sources (under the sibling templates/ directory of a committed Chart.yaml, including nested and non-YAML files) are not raw IaC manifests. The scanner never reads or evaluates their bodies. Each non-excluded template produces a helm_template_unrendered warning rather than an ordinary YAML parse error or a verified edge, and the repository remains incomplete. Static manifests outside template directories continue to be scanned; dynamic rendered edges, chart dependency resolution and values-specific release coverage are not established by this catalog.

## Generated Artifacts

1. **Machine-readable graph (`docs/DEPENDENCIES.json`, `schema_version: 1`):**
   - `census`: status, organization, credential-visible expected count (when known) and member disposition counts; older/offline catalogs are `unknown`.
   - `repos`: per-repository scan status (`scanned` | `incomplete` | `excluded`), resolved `source_ref` / `source_sha`, scanned manifest paths, and reason if incomplete/excluded.
   - `edges`: deduplicated, deterministically sorted typed dependency edges (`consumer_repo`, `consumer_path`, `source_ref`, `source_sha`, `provider`, `provider_repo`, `version`, `digest`, `kind`, `scope`, `provenance`).
   - `issues`: structured findings (`wfctl_lock_manifest_sha_mismatch`, `wfctl_lock_version_mismatch`, `min_engine_mismatch`, `local_go_replace`, `unverified_dynamic_ref`, `scan_incomplete`, `manifest_parse_error`, etc.).
   - `summary`: deterministic counts by repo status, edge kind, edge scope, distinct providers/consumers, and issues.
2. **Concise human-readable index (`docs/DEPENDENCIES.md`):**
   - Summary metrics, incomplete/excluded scan notices, mismatch/integrity warnings, and a reverse-dependency provider table showing consumer counts and pinned version spread.

## Edge Classification

- **Kinds:** `go_module`, `go_replace`, `wfctl_plugin`, `wfctl_lock`, `plugin_min_engine`, `plugin_dependency`, `github_action`, `cli_pin`, `oci_image`, `iac_provider`, `iac_state_backend`.
- **Scopes:** `runtime`, `nested_module`, `tool_ci`, `example`, `historical`, `unverified`.
- **Query defaults:** Reverse-dependency and cascade queries include `runtime`, `nested_module`, and `tool_ci` by default, while excluding `example`, `historical`, and `unverified` unless explicitly opted in (`--include-examples`, `--include-historical`, `--include-unverified`) and reporting how many edges were filtered.

## Cascade Ordering & Cycle Handling

- `CascadeOrder` constructs the downstream subgraph reachable from a target provider and runs:
  1. Tarjan's SCC algorithm to detect all strongly connected components of size > 1 (cycles), sorted lexically and reported in `cycles`.
  2. Kahn's wave-based topological sort with lexical tie-breaking at every wave, producing deterministic `waves` (`wave 0` = seed, `wave 1` = direct consumers, `wave 2+` = transitive consumers).
  3. Any nodes inside or downstream of a cycle are explicitly reported in `cycles` and `blocked_by_cycles` — cycles are never silently dropped or auto-merged.

## Staged Implementation Plan

1. **Milestone 1 (Implemented here — Read-only Discovery, Catalog & Query):**
   - `internal/deps`: default-branch git tree scanner, deterministic Go/wfctl/lock/plugin/GitHub-workflow/Dockerfile/IaC parsers, lockfile & `minEngineVersion` consistency checks, JSON + Markdown renderers, reverse-dependency & topological cascade query engine with cycle reporting.
   - `cmd/portfolio`: `wfctl portfolio deps scan|reverse|cascade` subcommands and opt-in `wfctl portfolio scan --deps`, all guarded by V7 `AssertTargetPrivate` on write paths.
   - Fixture-driven unit and end-to-end tests covering all edge types, duplicates, incomplete repos, sorting determinism, version constraints, cycles, and privacy invariants.
2. **Milestone 2 (Workspace Adoption — Follow-up in Private Workspace):**
   - Run `wfctl portfolio deps scan` against the private `GoCodeAlone/workspace` checkout to generate `docs/DEPENDENCIES.json` and `docs/DEPENDENCIES.md` alongside `PORTFOLIO.md`.
   - Validate findings against active release waves (e.g., `workflow` v0.93.0, `workflow-plugin-digitalocean` v2.2.0).
3. **Milestone 3 (Release Cascade Integration — Future):**
   - Feed read-only `deps cascade --json` wave output into existing version-aware release/migration checklists and existing repository `dependency-update.yml` workflows (human/coordinator reviewed; no auto-merge, no new release system).
