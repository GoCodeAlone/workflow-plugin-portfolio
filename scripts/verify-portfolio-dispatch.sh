#!/usr/bin/env bash
# Verify the actual native CLI binary. A GoReleaser post-build hook checks the
# native binary before publication; the artifact inventory check is mandatory
# even if the native build was inadvertently omitted.
set -euo pipefail
fail() { printf '::error::%s\n' "$1" >&2; exit 1; }

case "${1-}" in
  --build-target)
    [[ $# == 3 ]] || fail 'Expected build target and binary path'
    host="$(go env GOHOSTOS)_$(go env GOHOSTARCH)"
    case "$2" in
      "$host"|"${host}_"*) binary="$3" ;;
      *) printf 'Cross target %s: native execution not applicable\n' "$2"; exit 0 ;;
    esac
    ;;
  --artifacts)
    [[ $# == 2 && -f "$2" && ! -L "$2" ]] || fail 'Artifact inventory is missing or invalid'
    os="$(go env GOHOSTOS)"
    arch="$(go env GOHOSTARCH)"
    if ! binary="$(jq -er --arg os "$os" --arg arch "$arch" '
      if type != "array" then error("expected artifact array") else
        map(select(.type == "Binary" and .goos == $os and .goarch == $arch and .name == "portfolio"))
        | if length == 1 and (.[0].path | type == "string" and length > 0)
          then .[0].path else error("expected exactly one native portfolio binary") end
      end' "$2")"; then
      fail 'Expected exactly one identifiable native portfolio artifact'
    fi
    root="$(cd -- "$(dirname -- "$2")" && pwd -P)"
    if ! parent="$(cd -- "$(dirname -- "$binary")" && pwd -P)"; then fail 'Native artifact parent missing'; fi
    binary="$parent/$(basename -- "$binary")"
    [[ "$binary" == "$root/"* ]] || fail 'Native artifact escapes release directory'
    ;;
  *)
    [[ $# == 1 ]] || fail 'Expected portfolio binary path'
    binary="$1"
    ;;
esac
# Execute the checked file, never a similarly named binary resolved from PATH.
if ! parent="$(cd -- "$(dirname -- "$binary")" && pwd -P)"; then fail 'Native binary parent missing'; fi
binary="$parent/$(basename -- "$binary")"
[[ "$(basename -- "$binary")" == portfolio && -f "$binary" && -x "$binary" && ! -L "$binary" ]] || fail 'Native portfolio binary missing, invalid or not executable'

scratch="$(mktemp -d)"
trap 'rm -rf -- "$scratch"' EXIT
mkdir -p "$scratch/docs"
printf '# Portfolio Catalog\n' > "$scratch/docs/PORTFOLIO.md"
out="$("$binary" --wfctl-cli portfolio scan --help)"
[[ "$out" == *'portfolio scan <workspace-root>'* ]] || fail 'Scan CLI dispatch did not return expected help'
out="$("$binary" --wfctl-cli portfolio deps --help)"
[[ "$out" == *'portfolio deps scan <workspace-root>'* ]] || fail 'Dependency CLI dispatch did not return expected help'
out="$("$binary" --wfctl-cli portfolio status "$scratch")"
[[ "$out" == *'portfolio status: 0 project(s)'* ]] || fail 'Read-only portfolio fixture dispatch failed'
printf 'Native portfolio CLI dispatch verified\n'
