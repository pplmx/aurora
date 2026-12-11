# Aurora Project Commands

# Default recipe to show help
default:
    @just --list

# Download dependencies
dep:
    go mod download

# Run the linter with errcheck disabled: most findings are safe patterns like
# db.Close in cleanup.

# Run the linter (errcheck disabled)
lint:
    golangci-lint run

# Run tests
test:
    CGO_ENABLED=0 go test ./...

# Run the tests in random order to surface order dependencies
test-shuffle:
    CGO_ENABLED=0 go test -count=1 -shuffle=on ./...

# Run tests with the race detector (needs cgo; the desktop has its own)
race:
    CGO_ENABLED=1 go test -race -count=1 ./...

# Run every local gate: format, vet, tests, lint and coverage floors
verify: check-verify test lint coverage-floor desktop-check desktop-coverage-floor

# Enforce the documented coverage floor on the module domain and app packages
# (the composition root under internal/app/container is wiring, not a module).

# Check the domain and app coverage floor
coverage-floor:
    CGO_ENABLED=0 go test -coverprofile=coverage-floor.out ./internal/domain/... ./internal/app/...
    CGO_ENABLED=0 go run ./tools/coverfloor -profile coverage-floor.out -floor 80

# Run tests with coverage
test-coverage:
    CGO_ENABLED=0 go test ./... -coverprofile=coverage.out

# Run the performance baseline in ./bench. Extra arguments go to `go test`, e.g.
# `just bench -benchtime=3x` or `just bench -cpuprofile=/tmp/cpu.out`.
# Benchmark names carry their dataset size; docs/quality/baseline.md holds the
# reference numbers and the machine they came from.
# Performance baseline in ./bench (dataset size is in each name).
bench *ARGS:
    CGO_ENABLED=0 go test ./bench/ -run '^$' -bench . -benchmem {{ARGS}}

# Run the TLA+ model checks. Needs Java 17+ and tla2tools.jar; point
# TLA2TOOLS at the jar (see formal/README.md for the download URL).
formal:
    @test -n "$TLA2TOOLS" || { echo "set TLA2TOOLS=/path/to/tla2tools.jar (see formal/README.md)"; exit 1; }
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Token.cfg formal/tla/Token.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Nonce.cfg formal/tla/Nonce.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Voting.cfg formal/tla/Voting.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Ledger.cfg formal/tla/Ledger.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/NFT.cfg formal/tla/NFT.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Allowance.cfg formal/tla/Allowance.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Integrity.cfg formal/tla/Integrity.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Outbox.cfg formal/tla/Outbox.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Backup.cfg formal/tla/Backup.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Create.cfg formal/tla/Create.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Oracle.cfg formal/tla/Oracle.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/SSRF.cfg formal/tla/SSRF.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Index.cfg formal/tla/Index.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Search.cfg formal/tla/Search.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/RecordID.cfg formal/tla/RecordID.tla
    java -cp "$TLA2TOOLS" tlc2.TLC -deadlock -config formal/tla/Import.cfg formal/tla/Import.tla

# Code format and vet. The desktop is a nested module with its own formatter
# gate (`just desktop-check`); root gofmt/goimports must not walk into it, or
# the two recipes disagree about formatting map literals.

# Format the core module with gofmt and goimports, then vet
check:
    gofmt -l -s -w $(fd -e go -E desktop .)
    goimports -l -w $(fd -e go -E desktop .)
    CGO_ENABLED=0 go vet ./...

# Check formatting and vet without writing, for `verify`
check-verify:
    test -z "$(gofmt -l -s $(fd -e go -E desktop .))"
    test -z "$(goimports -l $(fd -e go -E desktop .))"
    CGO_ENABLED=0 go vet ./...

# Regenerate the Traditional Chinese catalogs from the Simplified ones
gen-zh-hant dict_dir *ARGS:
    CGO_ENABLED=0 go run ./tools/genzhhant -dict-dir {{dict_dir}} {{ARGS}}

# Build-time version info derived once, shared by every build recipe. Injects
# the real git ref (tag if reachable, else commit-ish) and build time into
# cmd.Version/cmd.BuildTime so `aurora version` reports what the binary is
# instead of the 0.0.1 placeholder (TASK-206).
ldflags := `printf '%s' "-s -w -X github.com/pplmx/aurora/cmd/aurora/cmd.Version=$(git describe --tags --always --dirty 2>/dev/null || git rev-parse --short HEAD) -X github.com/pplmx/aurora/cmd/aurora/cmd.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)"`

# Same refs injected into cmd/api's own package-main vars (the api recipe
# below); kept separate because the -X paths differ per binary.
api-ldflags := `printf '%s' "-s -w -X main.Version=$(git describe --tags --always --dirty 2>/dev/null || git rev-parse --short HEAD) -X main.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)"`

# Same refs for the MyGo desktop binary. It is built from desktop/ (a nested
# module), so this is the last ldflags var; it mirrors the two above.
desktop-ldflags := `printf '%s' "-s -w -X main.Version=$(git describe --tags --always --dirty 2>/dev/null || git rev-parse --short HEAD) -X main.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)"`

# Build all platforms, under the names the release publishes.
build: check test
    CGO_ENABLED=0 GOARCH=arm64 GOOS=darwin go build -trimpath -ldflags="{{ldflags}}" -o aurora-cli-darwin-arm64 ./cmd/aurora
    CGO_ENABLED=0 GOARCH=amd64 GOOS=darwin go build -trimpath -ldflags="{{ldflags}}" -o aurora-cli-darwin-amd64 ./cmd/aurora
    CGO_ENABLED=0 GOARCH=amd64 GOOS=linux go build -trimpath -ldflags="{{ldflags}}" -o aurora-cli-linux-amd64 ./cmd/aurora
    CGO_ENABLED=0 GOARCH=arm64 GOOS=linux go build -trimpath -ldflags="{{ldflags}}" -o aurora-cli-linux-arm64 ./cmd/aurora
    CGO_ENABLED=0 GOARCH=amd64 GOOS=windows go build -trimpath -ldflags="{{ldflags}}" -o aurora-cli-windows-amd64.exe ./cmd/aurora

# Build for current platform
build-current:
    CGO_ENABLED=0 go build -trimpath -ldflags="{{ldflags}}" -o aurora ./cmd/aurora

# Build the standalone REST API binary (cmd/api). Injects the
# same git-derived version/build-time refs into cmd/api's own Version/BuildTime
# vars so `aurora-api --version` reports the real source ref, mirroring the
# CLI's ldflags above (TASK-267, ISS-263).

# Build the standalone REST API binary
api:
    CGO_ENABLED=0 go build -trimpath -ldflags="{{api-ldflags}}" -o aurora-api ./cmd/api

# The desktop shell is a nested Go module: its MyGo toolchain stays out of the
# root build graph (that is why this is a separate `cd desktop` build). The Go
# 1.27 toolchain compiles it; storage is pure Go.

# Build the MyGo desktop shell
desktop:
    cd desktop && CGO_ENABLED=0 go build -trimpath -ldflags="{{desktop-ldflags}}" -o ../aurora-desktop ./cmd/aurora-desktop

# Check for a newer MyGo release before desktop work.

# Check for a newer MyGo release
desktop-deps:
    cd desktop && go list -m -u github.com/egoist/mygo

# Update MyGo to the latest release, then let Go reconcile the nested module.

# Update MyGo to the latest release
desktop-update-mygo:
    cd desktop && go get github.com/egoist/mygo@latest
    cd desktop && go mod tidy

# Run the desktop shell (build first, then window)
desktop-run: desktop
    ./aurora-desktop

# Test the desktop module. `just test` only covers the core module, so the
# shell's own tests (native widget rendering, launch intents, export/import)
# need their own entry point: a broken window layer must not pass CI silently
# just because its module is nested.

# Test the desktop module
desktop-test:
    cd desktop && CGO_ENABLED=0 go test -count=1 ./...

# The capture scratch tests (zz_*_test.go, excluded from git) are skipped by name;
# they are local captures, not part of the suite.

# Run the desktop tests in a random order to surface order dependencies
desktop-test-shuffle:
    cd desktop && CGO_ENABLED=0 go test -count=1 -shuffle=on -skip '^TestCapture' ./...

# Every mandatory desktop gate that works in a cgo-free Go sandbox. Kept as a
# recipe so a local run and CI cannot drift: `just test`/`just check` at the
# root do not look inside a nested module at all, so without one of these a
# broken window layer passes every gate.

# Run every cgo-free desktop gate
desktop-check:
    cd desktop && out=$(gofmt -l .) && test -z "$out" && echo "gofmt: clean" || { echo "gofmt would change: $out"; exit 1; }
    cd desktop && CGO_ENABLED=0 go build ./...
    cd desktop && CGO_ENABLED=0 go vet ./...
    cd desktop && golangci-lint run --config ../.golangci.yml ./...
    cd desktop && CGO_ENABLED=0 go test -coverprofile=coverage-desktop.out -count=1 ./...

# Run one package verbosely, keeping the whole output in a file. A gate that
# prints only the last line loses the failing test's name, which is the one fact
# needed to fix an intermittent failure; this recipe keeps the evidence.
#
# Usage: just desktop-verbose [package] [test-name-filter]
#
# One verbose run of a package, output kept at /tmp.
desktop-verbose package="github.com/pplmx/aurora/desktop/internal/nativeui" filter="":
    cd desktop && CGO_ENABLED=0 go test -count=1 -v -run "{{filter}}" {{package}} > /tmp/aurora-verbose.log 2>&1 || { echo "FAILED — full output at /tmp/aurora-verbose.log"; grep -A 25 -- '--- FAIL' /tmp/aurora-verbose.log | head -80; exit 1; }
    @echo "ok — full output at /tmp/aurora-verbose.log"

# Stress one package N times. A `-count` run repeats every test in the package,
# so an intermittent failure surfaces with its own name in the output.
#
# Usage: just desktop-stress [runs] [package]
#
# Repeats one package N times to surface an intermittent failure.
desktop-stress runs="10" package="github.com/pplmx/aurora/desktop/internal/nativeui":
    cd desktop && CGO_ENABLED=0 go test -count={{runs}} -v {{package}} > /tmp/aurora-stress.log 2>&1 || { echo "FAILED — full output at /tmp/aurora-stress.log"; grep -A 25 -- '--- FAIL' /tmp/aurora-stress.log | head -80; exit 1; }
    @echo "{{runs}} runs passed"

# The views carry the behaviour and the adapters carry the platform glue; a
# floor keeps a refactor from deleting the tests that cover them. The command
# binaries are wiring and stay out of the check.

# Check the desktop coverage floor
desktop-coverage-floor:
    cd desktop && test -f coverage-desktop.out || CGO_ENABLED=0 go test -coverprofile=coverage-desktop.out ./internal/...
    cd desktop && CGO_ENABLED=0 go run ../tools/coverfloor/main.go -profile coverage-desktop.out -prefixes github.com/pplmx/aurora/desktop/internal/ -exclude "" -floor 70

# The race detector needs cgo even when every production dependency is pure
# Go. Keep it as an explicit opt-in so `desktop-check` remains usable in a
# sandbox with no C compiler while CI still runs the stronger gate.

# The timeout is load-bearing, not decoration. This package rasterizes hundreds
# of full windows through MyGo's software renderer, and `-race` instruments that
# work, so the suite needs far more than Go's 10-minute default: measured 1160s
# (19 minutes) at GOMAXPROCS=2, a two-core box like a CI runner. At the default
# it fails as "panic: test timed out" naming whichever test was running, which
# reads as a deadlock and sent two investigations after a hang that was not
# there. 40m leaves room for a slower runner without hiding a real hang forever.

# Run the desktop tests under the race detector
desktop-race:
    cd desktop && CGO_ENABLED=1 go test -race -count=1 -timeout 40m ./...

# The capture scratch tests (zz_*_test.go, excluded from git) render and PNG-encode
# a dozen full windows, which the detector turns into a near-hang while it times the
# image encoder rather than this window.

# Run the race detector for the window packages only
desktop-race-window:
    cd desktop && CGO_ENABLED=1 go test -race -count=1 -timeout 40m -skip '^TestCapture' ./internal/nativeui/ ./internal/deskapp/ ./cmd/...

# Open the real window and capture each page as a PNG through MyGo's automation
# plugin. The offscreen tester covers rendering, but only this path proves a
# built binary draws what the tests expect; it complements the packaging job's
# Xvfb smoke. Pass page ids to limit the run: `just desktop-shot token nft`.
# Needs a display; Linux without one starts an Xvfb. Every run recreates the
# data directory, so set AURORA_E2E_SEED=1 for captures with records; the
# script header lists the light-theme and narrow-window variants.

# Capture each page in the real window as a PNG
desktop-shot *PAGES:
    desktop/scripts/e2e-window.sh {{PAGES}}

# Package the desktop app with `go tool mygo build` (desktop/mygo.config.ts):
# a native executable, a desktop entry that registers aurora:// links, a
# Debian package and an installable tarball under dist/desktop/<os>-<arch>/.
# The mygo CLI is a module tool in desktop/go.mod, so its version is pinned
# like any other dependency. Needs Go 1.27; storage is pure Go, so packaging
# works without a native C toolchain.

# Package the desktop app with go tool mygo
desktop-package *ARGS:
    cd desktop && CGO_ENABLED=0 go tool mygo build {{ARGS}}

# Build for this platform and run a sample draw
run: build-current
    ./aurora lottery create -p "A,B,C" -s "seed" -c 3

# Build Docker image (version/build-time carried in as build args so the
# image's `aurora version` reports the real source ref, TASK-206).

# Build the Docker image
image:
    docker build --build-arg VERSION="$(git describe --tags --always --dirty 2>/dev/null || git rev-parse --short HEAD)" --build-arg BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)" -t pplmx/aurora .

# The image is a one-shot CLI toolbox, not a daemon: run a command in it with
# `docker compose run --rm aurora <command>` (see compose.yml).

# Clean up
clean:
    go clean
    docker compose down
    rm -f aurora-* ./aurora
    rm -f coverage.out
