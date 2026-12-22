# Sourced by run.sh: the exit trap's body. It may stop a gpg-agent only when GNUPGHOME is a directory under the run's own temp
# directory ($1): never the user's real agent (their ~/.gnupg, or whatever GNUPGHOME was in their shell), whose death would end a
# live unlock. Tested by cleanup_test.sh.
. "$(dirname "${BASH_SOURCE[0]}")/../stopwait.sh"
smoke_cleanup() {
  local tmp="$1" g="${GNUPGHOME:-}"
  if [ -n "$tmp" ] && [ -n "$g" ] && [ "$g" != "$HOME/.gnupg" ] && case "$g" in "$tmp"/*) true ;; *) false ;; esac; then
    gpgconf --kill gpg-agent 2>/dev/null || true
  fi
  # Stop the run's servers and wait for them to be gone: one still writing makes rm -rf fail with "Directory not empty".
  # The agents' holders are detached from the shell (not jobs), so they are found by the binary of this run's own
  # directory (the same as tools/uitest/run.sh).
  local pids; pids="$(jobs -p) $([ -n "$tmp" ] && pgrep -f -- "$tmp/comebye holder run" || true)"
  # shellcheck disable=SC2086
  stop_and_wait $pids || true
  [ -n "$tmp" ] || return 0
  local i
  for i in 1 2 3; do rm -rf "$tmp" 2>/dev/null && return 0; sleep 0.5; done
  # Still not empty: name what holds it, then fail loudly (one more rm, whose error is the one shown).
  echo "smoke_cleanup: $tmp is still written to by:" >&2
  pgrep -af -- "$tmp" >&2 || true
  rm -rf "$tmp"
}
