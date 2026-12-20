#!/bin/sh
# Cross-builds the Linux test binaries + lazarus (CGO_ENABLED=0) on the host and runs them in
# throwaway Ubuntu LTS and Fedora containers (docker run --rm). No Go toolchain image is
# needed. Usage: scripts/linux/run-tests.sh [ubuntu] [fedora]
set -eu
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
HERE="$ROOT/scripts/linux"
OUT=$(mktemp -d "${TMPDIR:-/tmp}/lazarus-linux-XXXXXX")
trap 'rm -rf "$OUT"' EXIT
case "$(uname -m)" in arm64|aarch64) ARCH=arm64 ;; *) ARCH=amd64 ;; esac
DISTROS=${*:-ubuntu fedora}

echo "building linux/$ARCH binaries into $OUT"
cd "$ROOT"
export GOOS=linux GOARCH=$ARCH CGO_ENABLED=0
go test -c -o "$OUT/linux.test" ./internal/platform/linux
go test -c -o "$OUT/kitty.test" ./internal/adapters/terminal/kitty
go test -c -o "$OUT/wezterm.test" ./internal/adapters/terminal/wezterm
go build -trimpath -o "$OUT/lazarus" ./cmd/lazarus
# core + shell unit tests and the §19 crash scenario (integration tag) on Linux too
for p in core/restore core/resume core/snapshot core/policy core/model store/fs hook adapters/shell/zsh adapters/shell/shellstate adapters/agent/claudecode adapters/mux/tmux; do
  go test -c -o "$OUT/$(echo $p | tr / _).test" "./internal/$p"
done
go test -c -tags integration -o "$OUT/crash.test" ./internal/app
mkdir -p "$OUT/testdata"
cp "$HERE/in-container.sh" "$HERE/smoke.sh" "$OUT/"
# test binaries read testdata relative to their working directory
cp -R internal/adapters/terminal/kitty/testdata "$OUT/testdata-kitty"
cp -R testdata "$OUT/testdata-root"
unset GOOS GOARCH CGO_ENABLED
chmod -R a+rX "$OUT"

status=0
for d in $DISTROS; do
  img="lazarus-linux-test:$d"
  echo "building image $img"
  docker build -q -t "$img" -f "$HERE/Dockerfile.$d" "$HERE" >/dev/null
  echo "running tests in $img"
  # --rm: the container is removed afterwards. strace needs ptrace (allowed by Docker's
  # default seccomp profile on kernels >= 4.8).
  if ! docker run --rm --init -v "$OUT:/work:ro" "$img" sh -c 'mkdir -p /tmp/kt && cp -R /work/testdata-kitty /tmp/kt/testdata && cd /tmp/kt && exec sh /work/in-container.sh'; then
    status=1
  fi
done
exit $status
