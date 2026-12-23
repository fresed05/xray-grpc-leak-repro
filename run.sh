#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/xray-grpc.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
trap 'exit 1' HUP INT TERM
export GOWORK=off XRAY_LAB_TLS=1
export GOMAXPROCS="${GOMAXPROCS:-3}"
case ${1:-compare} in
  compare) tag=v26.12.22; rev=cb0b20ee851d7fd68a903756b0c6ae3cd6486349 ;;
  archive) tag=v26.11.9; rev=676eaf66f8f05d4d558ee7a74b4736623d3feeb9 ;;
  *) printf 'Usage: %s [compare|archive]\n' "$0" >&2; exit 2 ;;
esac
git clone -q --depth 1 -b "$tag" -c advice.detachedHead=false https://github.com/XTLS/Xray-core.git "$work/core"
cd "$work/core"
[ "$(git rev-parse HEAD)" = "$rev" ] || { echo 'Unexpected upstream commit' >&2; exit 1; }
go version
if [ "$tag" = v26.11.9 ]; then
  git apply --check "$root"/archive/*.patch
  git apply "$root"/archive/*.patch
  go test -count=1 -race -timeout=90s -run '^Test(GRPCStreamLifetime|MutexWriterInterruptAndClose|ClientWorkerCloseInterruptsOutboundReader|CustomXtlsPaddingPreservesBoundaryPayloads)$' ./transport/internet/grpc ./common/mux ./proxy
  exit 0
fi
pkg=./transport/internet/grpc
cp "$root"/tests/*_test.go "$pkg/"
git apply --check "$root/patches/grpc-close.patch"
measure() {
  go test -timeout=90s -count=1 -v -run '^TestStreamRetentionLab$' "$pkg" >"$work/log" 2>&1 || { cat "$work/log" >&2; exit 1; }
  grep -E 'samples=|after parent cancel:' "$work/log"
}
echo 'Stock: both streams should stay open past the test deadline.'
if go test -timeout=60s -count=1 -run '^TestGRPCStreamLifetime$' "$pkg" >"$work/log" 2>&1; then
  echo 'Unexpected pass on stock Xray' >&2; exit 1
fi
for mode in false true; do
  grep -F -- "--- FAIL: TestGRPCStreamLifetime/multi=$mode " "$work/log" || { cat "$work/log" >&2; exit 1; }
done
[ "$(grep -c 'Close did not release the RPC' "$work/log")" = 2 ] || { cat "$work/log" >&2; exit 1; }
measure
echo 'Patched: both streams should close independently.'
git apply "$root/patches/grpc-close.patch"
go test -count=1 -timeout=60s -run '^TestGRPCStreamLifetime$' "$pkg"
measure
go test -race -short -timeout=90s -count=1 "$pkg/..."
