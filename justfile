# island dev tasks. Run `just` with no args to list recipes.

set shell := ["bash", "-uc"]

repo := justfile_directory()

# List available recipes
default:
    @just --list

# Build the binary into ./island, with the http route forwarder embedded
build: forwarder
    go build -o "{{repo}}/island" ./cmd/island

# Cross-compile the http route forwarder (linux, this GOARCH) for embedding
forwarder:
    go generate ./internal/httpfwd

# Run the unit tests
test:
    go test ./...

# Format, vet, test — the gate before a commit
check: fmt
    go vet ./...
    go test ./...

# The source digest `island version` shows for this tree, computed by the
# shell rather than the binary. A build of this tree on any machine must show
# the same; if it doesn't, the digest doesn't identify what a binary was built
# from.
source:
    #!/usr/bin/env bash
    set -euo pipefail
    cd "{{repo}}"
    sum=$(command -v sha256sum || echo "shasum -a 256")
    { ls go.mod *.go cmd/*/*.go internal/*/*.go internal/*/*/*.go | grep -v '_test\.go$'; find templates -type f; echo skill/SKILL.md; } \
        | LC_ALL=C sort | xargs $sum | $sum | cut -c1-16

# Format all Go source
fmt:
    gofmt -w "{{repo}}/cmd" "{{repo}}/internal" "{{repo}}"/*.go

# Install the binary AND refresh installed copies of the skill.
#
# Both, because the skill describes the CLI: a stale copy describes commands
# that no longer exist, and nothing reports the mismatch. Only profiles that
# already carry the skill are refreshed; the first install is deliberate.
install: forwarder
    #!/usr/bin/env bash
    set -euo pipefail
    go install ./cmd/island
    installed=0
    for d in "${CLAUDE_CONFIG_DIR:-}" "$HOME"/.claude*; do
        [ -n "$d" ] || continue
        [ -f "$d/skills/island/SKILL.md" ] || continue
        case " ${done_dirs:-} " in *" $d "*) continue ;; esac
        done_dirs="${done_dirs:-} $d"
        CLAUDE_CONFIG_DIR="$d" go run ./cmd/island install-skill --target claude --apply --force
        installed=$((installed + 1))
    done
    if [ -f "$HOME/.agents/skills/island/SKILL.md" ]; then
        go run ./cmd/island install-skill --target agents --apply --force
        installed=$((installed + 1))
    fi
    if [ "$installed" -eq 0 ]; then
        echo
        echo "binary installed; no skill copies to refresh."
        echo "first install into a profile:"
        echo "  island install-skill --target claude --apply   # CLAUDE_CONFIG_DIR picks a non-default profile"
    fi
