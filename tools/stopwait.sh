# Sourced by the shell scripts that start servers of their own and then delete the folder those write in.
#
#   stop_and_wait [-t SECONDS] PID...
#
# SIGTERM each pid, wait until every one has exited (up to SECONDS, default 5), then SIGKILL what is left and wait for that
# too. A server still flushing its state while `rm -rf` runs makes it fail with "Directory not empty", so a clean-up kills,
# waits, and only then deletes. One that did not stop on SIGTERM is named on stderr, so a process that outlives its test is
# seen. Returns 1 if any needed SIGKILL (callers in an exit trap may ignore it). Pids that are not running are skipped.
stop_and_wait() {
  local limit=5 p i left=() alive=()
  if [ "${1:-}" = -t ]; then limit="$2"; shift 2; fi
  for p in "$@"; do
    [ -n "$p" ] && kill -0 "$p" 2>/dev/null && { kill "$p" 2>/dev/null || true; left+=("$p"); }
  done
  [ ${#left[@]} -gt 0 ] || return 0
  for ((i = 0; i < limit * 10; i++)); do
    alive=()
    for p in "${left[@]}"; do kill -0 "$p" 2>/dev/null && alive+=("$p"); done
    left=("${alive[@]}")
    [ ${#left[@]} -gt 0 ] || return 0
    sleep 0.1
  done
  for p in "${left[@]}"; do
    echo "stop_and_wait: pid $p still running ${limit} s after SIGTERM; sent SIGKILL" >&2
    kill -9 "$p" 2>/dev/null || true
  done
  for ((i = 0; i < 50; i++)); do
    alive=()
    for p in "${left[@]}"; do kill -0 "$p" 2>/dev/null && alive+=("$p"); done
    left=("${alive[@]}")
    [ ${#left[@]} -gt 0 ] || break
    sleep 0.1
  done
  return 1
}
