#!/usr/bin/env bash
# The guard in cleanup.sh: gpgconf runs only for a GNUPGHOME inside the run's temp directory. A fake gpgconf logs its calls.
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$here/cleanup.sh"
work="$(mktemp -d)"; trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin"; printf '#!/bin/sh\necho "$GNUPGHOME $*" >> "%s/calls"\n' "$work" > "$work/bin/gpgconf"; chmod +x "$work/bin/gpgconf"
export PATH="$work/bin:$PATH"
fail=0
try() { # name, GNUPGHOME (or "unset"), want calls
  local name="$1" g="$2" want="$3" tmp; tmp="$(mktemp -d)"; : > "$work/calls"
  if [ "$g" = unset ]; then unset GNUPGHOME; else export GNUPGHOME="${g//@TMP@/$tmp}"; fi
  smoke_cleanup "$tmp"
  local got; got="$(wc -l < "$work/calls" | tr -d ' ')"
  [ -d "$tmp" ] && { echo "FAIL $name: the temp directory is still there"; fail=1; }
  if [ "$got" != "$want" ]; then echo "FAIL $name: gpgconf ran $got times, want $want"; fail=1; else echo "ok   $name"; fi
}
HOME_REAL="$HOME"
try "unset GNUPGHOME: the user's own agent is left alone" unset 0
try "the real ~/.gnupg is left alone" "$HOME_REAL/.gnupg" 0
try "a directory outside the run's temp dir is left alone" "/tmp/somebody-elses-gnupg" 0
try "the run's own GNUPGHOME is cleaned up" "@TMP@/gnupg" 1

# (writer execs, so the job is the writing shell itself: cleanup's SIGTERM reaches it, and nothing is left running.)
# A server that is still writing when the clean-up starts: a job of the shell, and a holder detached from it (setsid, so not
# a job), both flushing state for 400 ms after SIGTERM. Cleanup must wait for both, then remove the directory with no error.
writer() { # DIR
  exec sh -c 'd=$1; trap "i=0; while [ \$i -lt 80 ]; do echo x >> \$d/state/f\$i; i=\$((i+1)); sleep 0.005; done; exit 0" TERM
    mkdir -p "$d/state"; while :; do echo x > "$d/state/s"; sleep 0.01; done' writer "$1"
}
for round in 1 2 3 4 5; do
  tmp="$(mktemp -d)"; mkdir -p "$tmp/state"; for i in $(seq 3000); do : > "$tmp/state/pre$i"; done
  cat >"$tmp/comebye" <<'SH' # a stand-in for the holder: "sh $tmp/comebye holder run DIR" shows in the process list as the real one does
d="$(dirname "$0")"; trap 'i=0; while [ $i -lt 80 ]; do echo x >> "$d/state/h$i"; i=$((i+1)); sleep 0.005; done; exit 0' TERM
while :; do echo x > "$d/state/h"; sleep 0.01; done
SH
  writer "$tmp" & # a job
  setsid sh "$tmp/comebye" holder run & # detached from the shell: not a job
  sleep 0.3
  smoke_cleanup "$tmp" 2>"$work/err"; rc=$?; err="$(cat "$work/err")" # not in $(...): its subshell would have no jobs
  left="$(pgrep -f -- "$tmp" | grep -vx "$$" || true)"
  [ -z "$left" ] || { echo "FAIL round $round: still running after the clean-up: $(tr '\n' ' ' <<<"$left")"; fail=1; kill -9 $left 2>/dev/null; }
  if [ $rc = 0 ] && [ -z "$err" ] && [ ! -e "$tmp" ]; then echo "ok   a server still writing, a job and a detached holder: waited for, then removed (round $round)"
  else echo "FAIL round $round: cleanup rc=$rc: $err"; fail=1; rm -rf "$tmp"; fi
done
exit $fail
