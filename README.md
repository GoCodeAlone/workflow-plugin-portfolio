# workflow-plugin-portfolio

`workflow-plugin-portfolio` is a wfctl CLI plugin that generates a cross-repo
portfolio catalog and deterministic reverse-dependency graph: it walks the
sibling git repositories under a workspace root, dedupes by remote URL,
captures per-repo git/GitHub/capability facts, and scans default-branch
manifests (`go.mod`, `wfctl.yaml`, `.wfctl-lock.yaml`, `plugin.json`,
`.github/workflows/*`, `Dockerfile*`, and IaC/compose YAML) to emit a portable
catalog and cascade index. It is invoked by wfctl via the
`capabilities.cliCommands` plugin contract.

## Usage

```
wfctl portfolio scan <workspace-root> [--taxonomy <path>] [--deps]
wfctl portfolio status <workspace-root>
wfctl portfolio deps scan <workspace-root> [--out-json <path>] [--out-md <path>]
wfctl portfolio deps reverse <workspace-root> <target> [--json] [--include-examples]
wfctl portfolio deps cascade <workspace-root> <target> [--json] [--include-examples]
```

See [docs/REVERSE-DEPS-DESIGN.md](docs/REVERSE-DEPS-DESIGN.md) for the
reverse-dependency catalog schema, privacy/visibility invariants, cycle
handling, and staged rollout plan.

Bounded scans are unavailable. On `deps scan`, either `--targets` or
`--out-receipt` selects a refusal-only preflight. It expects a workspace,
all four explicit paths (selector, receipt, JSON and Markdown), and a local
regular JSON selector of at most 64 KiB with three distinct pinned targets.
Only Linux and macOS inspect the selector. Other platforms reject it unopened.
It returns exit 2 for invalid input or exit 3 for a policy refusal.
Even a well-formed private request with `guard: approved` returns
`code=read_authority_required`. The preflight never discovers repositories,
contacts GitHub or writes a receipt or catalog.

The plugin binary is invoked by wfctl as `portfolio --wfctl-cli portfolio <subcommand>`;
end users call it through `wfctl portfolio ...`.

## Validation and releases

PRs and main run module verification/tidy, native Go race tests, vet, a
real CLI build/dispatch against a disposable fixture, and the plugin contract
validator on GitHub-hosted runners. The versioned `setup-wfctl` action installs
the pinned validation CLI; the plugin's existing minimum engine version and
Go dependency version are unchanged.

GoReleaser checks the actual native binary in a post-build hook before
publication. The release workflow also requires exactly one matching native
binary in `dist/artifacts.json` and repeats the dispatch check before allowing
registry notification. Cross-compiled binaries are not executed on the host.
The existing GoReleaser publishing and registry notification paths are retained.
