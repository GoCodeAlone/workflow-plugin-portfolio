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

The plugin binary is invoked by wfctl as `portfolio --wfctl-cli portfolio <subcommand>`;
end users call it through `wfctl portfolio ...`.
