# Instructions for agents working in this repository

[CONTRIBUTING.md](CONTRIBUTING.md) has the rules; this is what agents most often miss.

## Long test runs go to a test VM

On a machine with a test VM configured, send every long run there, start it as soon as the code is committed, and run
independent suites side by side in the background:

    tools/ci/gotest.sh               # Go, the whole set: never a plain go test ./...
    tools/ci/browser.sh changed      # browser suites
    tools/smoke/run.sh               # the day in the life
    tools/ci/flakes.sh repeat N S    # hunting a flake
    tools/ci/prelanding.sh           # the land check (holds the three above it)

Stays here: one Go package or `-run`, one or two browser scripts, and whatever needs this machine's herdr, ports or
sign-in. A machine with no test VM runs all of these locally, as before. Details:
[docs/test-tiers.md](docs/test-tiers.md#what-runs-on-a-test-vm).
