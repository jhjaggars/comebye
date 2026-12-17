# shellcheck shell=bash
# The shell side of a throwaway hub (internal/throwaway is the hub's side,
# comebye serve -throwaway ROOT). Sourced by every harness this repository
# offers that starts a hub or agents: tools/uitest/dev.sh, tools/uitest/run.sh,
# tools/smoke/run.sh and tools/livecheck/realherdr.sh. A throwaway hub, its
# fake or real herdr and its agents must never reach the real hub or the real
# host's state, by code:
#
#   throwaway_guard        refuse to start when the environment carries a real agent's identity or a hub
#                          (an agent pane's HERDR_*, COMEBYE_URL, COMEBYE_STATE_DIR, a token): start such a
#                          harness from a clean environment, env -i HOME="$HOME" PATH="$PATH" SCRIPT ...
#   throwaway_run CMD...   run CMD (a harness) without what throwaway_guard refuses: how the repository's own runners
#                          (tools/ci/browser.sh, flakes.sh, prelanding.sh) start one from an agent's pane on purpose
#   throwaway_env ROOT     from then on, everything the harness starts runs with HOME=ROOT/home and no
#                          inherited COMEBYE_*, HERDR_* or state/config redirections (the Go caches are kept)
#
# Each hub the harness starts also gets -throwaway ROOT, which checks it all again and confines its
# clean-ups (the scratch prune, worktree removal) to ROOT.

throwaway_guard() {
  local bad=() k
  for k in $(throwaway_refused); do bad+=("$k"); done
  if [ "${#bad[@]}" -gt 0 ]; then
    {
      echo "$(basename "$0"): refusing to start: this environment belongs to a real agent or hub (${bad[*]}),"
      echo "so the throwaway hub or its agents could reach the real hub. Start it from a clean environment:"
      echo "  env -i HOME=\"\$HOME\" PATH=\"\$PATH\" $0 $*"
    } >&2
    exit 2
  fi
}

# The variables throwaway_guard refuses: an agent pane's herdr identity and socket, and the comebye settings that name a
# hub, its state or a credential.
throwaway_refused() {
  local k
  for k in $(compgen -e); do
    case "$k" in
      HERDR_* | HERDRPHONE_* | COMEBYE_URL | COMEBYE_STATE_DIR | COMEBYE_LOGIN | COMEBYE_PEERS | COMEBYE_SOCK | COMEBYE_*TOKEN*) echo "$k" ;;
    esac
  done
}

throwaway_run() {
  local unset=() k
  for k in $(throwaway_refused); do unset+=(-u "$k"); done
  env ${unset[@]+"${unset[@]}"} "$@"
}

throwaway_env() {
  local root="$1" k
  [ -n "$root" ] && [ "$root" != / ] || { echo "throwaway_env: no root" >&2; exit 2; }
  if command -v go >/dev/null 2>&1; then # keep the build caches: they are not state
    export GOPATH="${GOPATH:-$(go env GOPATH)}" GOCACHE="${GOCACHE:-$(go env GOCACHE)}" GOMODCACHE="${GOMODCACHE:-$(go env GOMODCACHE)}"
  fi
  for k in $(compgen -e); do
    case "$k" in
      COMEBYE_CAPPED | COMEBYE_LOCAL | COMEBYE_ON_VM | COMEBYE_VM_DECIDED) ;; # the CI wrappers' own markers
      COMEBYE_* | HERDR_* | HERDRPHONE_* | XDG_STATE_HOME | XDG_CONFIG_HOME | XDG_DATA_HOME | CLAUDE_CONFIG_DIR) unset "$k" ;;
    esac
  done
  export HOME="$root/home"
  mkdir -p "$HOME"
}
