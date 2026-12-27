#!/usr/bin/env bash
# Run the same Go benchmark binaries on one Linux CPU, in AB/BA order.
set -euo pipefail
cd "$(dirname "$0")/.."
out=${1:?provide a fresh results directory}
mkdir "$out"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"; if [ -n "${runner:-}" ]; then podman rm -f "$runner" >/dev/null; fi' EXIT
test "$(podman info --format '{{.Host.Security.Rootless}}')" = true
arch=$(podman info --format '{{.Host.Arch}}')
base=${BASE_REF:-v0.6.0-rc.2}
git archive "$base" core | tar -xf - -C "$tmp"
go version
git rev-parse "$base^{}"
for name in base candidate; do
  dir=core
  if [ "$name" = base ]; then dir="$tmp/core"; fi
  (cd "$dir" && GOWORK=off GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go test -c -o "$tmp/$name" ./httpx)
done
# Use Linux taskset in the offline Debian runner to pin the shell and both test binaries.
runner=$(podman create --network none --entrypoint taskset docker.io/library/rust:1.99-trixie -c "${BENCH_CPU:-0}" /bin/sh -ec '
  uname -srm
  grep Cpus_allowed_list /proc/self/status
  for name in base candidate candidate base; do
    echo "run $name"
    GOMAXPROCS=1 /tmp/"$name" -test.run="^$" -test.bench=. -test.benchmem -test.count=10
  done')
for name in base candidate; do podman cp "$tmp/$name" "$runner:/tmp/$name"; done
podman start -a "$runner" | tee "$out/raw.txt"
for name in base candidate; do
  awk -v name="$name" '$1=="run" {active=($2==name);next} active' "$out/raw.txt" >"$out/$name.txt"
done
benchstat "$out/base.txt" "$out/candidate.txt" | tee "$out/benchstat.txt"
python3 scripts/check_perf.py --min-samples 20 "$out/base.txt" "$out/candidate.txt" | tee "$out/verdict.txt"
