#!/usr/bin/env bash
# Self-test of tools/ci/private-names.mjs against a throwaway repository and a fake list (no network, about a second):
#   tools/ci/private_names_test.sh
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
fails=0; ok() { echo "ok   $1"; }; bad() { echo "FAIL $1"; fails=$((fails + 1)); }
h() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }

repo="$(mktemp -d)"; trap 'rm -rf "$repo"' EXIT
git -C "$repo" init -q
mkdir -p "$repo/web/vendor" "$repo/docs" "$repo/srv-zorbhost"
cat >"$repo/clean.go" <<'EOF'
package x // a zorb is not on the list, and neither is a zorbhostess
const host = "desk"
EOF
cat >"$repo/docs/hosts.md" <<'EOF'
line one
ssh Zorbhost to start
the hub at https://hub.quux-net.ts.net/p/1 answers
coord-zorbhost-2 is a pane name
func TestPeerWithZorbhostAbsent(t *testing.T) {}
the vm acme-vm7 is up; acme stays fine, so does vm7
the archive at store.quux-net.ts.net. is only named whole
EOF
printf 'a\r\nzorbhost\r\n' >"$repo/crlf.txt"
echo 'function zorbhost(){}' >"$repo/web/vendor/lib.min.js"
printf 'zorbhost\0binary' >"$repo/blob.bin"
touch "$repo/srv-zorbhost/x"
git -C "$repo" add -A

list="$(printf '# a comment\n%s\n%s\n%s\n%s\n' "$(h zorbhost)" "$(h quux-net)" "$(h acme-vm7)" "$(h store.quux-net.ts.net)")"
out="$(PRIVATE_NAME_HASHES="$list" node "$here/private-names.mjs" --dir "$repo" 2>&1)"; rc=$?
[ $rc -eq 1 ] && ok "hits exit 1" || bad "hits: rc=$rc"
want="crlf.txt:2
docs/hosts.md:2
docs/hosts.md:3
docs/hosts.md:4
docs/hosts.md:5
docs/hosts.md:6
docs/hosts.md:7
srv-zorbhost/x: the path"
got="$(sed -n 's/^  //p' <<<"$out" | sort)"
[ "$got" = "$want" ] && ok "every hit, file:line, nothing else" || bad "hits: got
$got
want
$want"
grep -qiE 'zorbhost|quux|acme' <<<"$(grep -v '^  ' <<<"$out")" && bad "a name is echoed: $out" || ok "no name echoed"
for x in "$(h zorbhost)" "$(h quux-net)"; do grep -q "${x:0:8}" <<<"$out" && bad "a hash is echoed"; done; ok "no hash echoed"

out="$(env -u PRIVATE_NAME_HASHES -u PRIVATE_NAME_HASHES_FILE node "$here/private-names.mjs" --dir "$repo" 2>&1)"; rc=$?
{ [ $rc -eq 0 ] && grep -q skipped <<<"$out"; } && ok "no list: skips with a note" || bad "no list: rc=$rc $out"

printf '%s\n' "$(h zorbhost)" >"$repo/../pn-list.$$"
out="$(env -u PRIVATE_NAME_HASHES PRIVATE_NAME_HASHES_FILE="$repo/../pn-list.$$" node "$here/private-names.mjs" --dir "$repo" 2>&1)"; rc=$?
rm -f "$repo/../pn-list.$$"
[ $rc -eq 1 ] && ok "list from a file" || bad "file list: rc=$rc $out"

out="$(PRIVATE_NAME_HASHES="not a hash" node "$here/private-names.mjs" --dir "$repo" 2>&1)"; rc=$?
[ $rc -eq 2 ] && ok "a list with no hashes is an error, not a pass" || bad "bad list: rc=$rc $out"

out="$(PRIVATE_NAME_HASHES="$(h nothere)" node "$here/private-names.mjs" --dir "$repo" 2>&1)"; rc=$?
{ [ $rc -eq 0 ] && grep -q 'private-names: ok' <<<"$out"; } && ok "no hit: ok" || bad "no hit: rc=$rc $out"

[ $fails -eq 0 ] && echo "private_names_test: all ok" || { echo "private_names_test: $fails failed"; exit 1; }
