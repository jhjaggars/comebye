#!/usr/bin/env bash
# The shepherd eval world: a real model in the shepherd's seat of a made-up plan in the middle of building, on a
# throwaway hub, with stand-ins for gh, ssh and git push, all inside a bubblewrap sandbox (it needs bwrap). By hand
# only; never in CI. See README.md.
#
#   env -i HOME="$HOME" PATH="$PATH" tools/shepherdeval/run.sh --case DIR --model sonnet --runs 5 [--out DIR]
#   env -i HOME="$HOME" PATH="$PATH" tools/shepherdeval/run.sh --case DIR --kind pi --model openai-codex/gpt-6-luna
#   tools/shepherdeval/run.sh --case DIR --validate           (only checks the case; needs no model)
#
# From an agent's pane, start it with throwaway_run (tools/throwaway.sh) as the repository's other runners do.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
. "$root/tools/throwaway.sh"
throwaway_guard "$@"

bin="$(mktemp -d)"
trap 'rm -rf "$bin"' EXIT
(cd "$root" && go build -o "$bin/comebye" . && go build -o "$bin/tool-proxy" ./tools/standin && go build -o "$bin/session-runner" ./tools/shepherdeval)
"$bin/session-runner" --comebye "$bin/comebye" --standin "$bin/tool-proxy" --attach "$root/tools/livecheck/attach.py" "$@"
