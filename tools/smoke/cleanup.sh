# Sourced by run.sh: the exit trap's body. It may stop a gpg-agent only when GNUPGHOME is a directory under the run's own temp
# directory ($1): never the user's real agent (their ~/.gnupg, or whatever GNUPGHOME was in their shell), whose death would end a
# live unlock. Tested by cleanup_test.sh.
. "$(dirname "${BASH_SOURCE[0]}")/../stopwait.sh"
smoke_cleanup() {
  local tmp="$1" g="${GNUPGHOME:-}"
  if [ -n "$tmp" ] && [ -n "$g" ] && [ "$g" != "$HOME/.gnupg" ] && case "$g" in "$tmp"/*) true ;; *) false ;; esac; then
    gpgconf --kill gpg-agent 2>/dev/null || true
  fi
  stop_and_wait $(jobs -p) || true # wait for them: one still writing makes rm -rf fail with "Directory not empty"
  [ -n "$tmp" ] && rm -rf "$tmp"
}
