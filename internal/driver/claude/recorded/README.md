# Recorded claude streams

One directory per pinned claude version (`Version` in version.go), written
by the live conformance test against that version:

    COMEBYE_CLAUDE_LIVE=1 COMEBYE_CLAUDE_RECORD=1 go test ./internal/driver/claude -run TestPinnedClaude -v

Each `<scenario>.jsonl` is what crossed the stream in one scenario, in
order, one JSON object per line: `{"dir":"in"|"out","line":"..."}` (in: what
comebye sent; out: what claude wrote). `meta.json` says which version wrote
them and when. The machine's paths, the home directory and opaque
signatures are replaced before they are written (scrub in live_test.go).

The fake claude (fake.go) replays these messages, so the conformance suite
in CI runs on what the pinned version really says. A pin with no directory
here fails `TestPinIsRecorded`, and a build with such a pin starts no
streamed agent.
