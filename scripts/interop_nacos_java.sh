#!/usr/bin/env bash
# REQ-ECO-011 / REQ-V2-S1-014. Nacos, Spring Cloud Alibaba and Go share a private loopback.
set -euo pipefail
cd "$(dirname "$0")/.."
fixture=examples/interop-nacos-java
nacos=docker.io/nacos/nacos-server:v2.4.3
if [[ "$(podman info --format '{{.Host.Security.Rootless}}')" != true ]]; then
  echo "A running rootless Podman service is required" >&2
  exit 1
fi
arch=$(podman info --format '{{.Host.Arch}}')
tmp=$(mktemp -d)
name="ggo-interop-$(basename "$tmp" | tr '[:upper:]' '[:lower:]')"
image="localhost/$name:live"
pod=""
cleanup() {
  status=$?
  if [[ -n "$pod" ]]; then
    if [[ $status != 0 ]]; then
      podman logs --tail=120 "$name-nacos" >&2 || true
      podman logs --tail=120 "$name-java" >&2 || true
    fi
    podman pod stop --time 10 "$pod" || status=1
    podman pod rm "$pod" || status=1
  fi
  if podman image exists "$image"; then
    podman rmi "$image" || status=1
  fi
  rm -r -- "$tmp"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
echo "REQ-ECO-011 REQ-V2-S1-014 $(date -u +%FT%TZ) $(git rev-parse HEAD) linux/$arch"
cp -R "$fixture"/java-sidecar/{Containerfile,pom.xml,src} "$tmp/"
(cd examples && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -tags=interop_live -o "$tmp/live.test" ./interop-nacos-java)
podman build --layers -t "$image" "$tmp"
pod=$(podman pod create --name "$name" --network=none)
podman run -d --pod "$pod" --name "$name-nacos" -e MODE=standalone \
  -e NACOS_SERVER_IP=127.0.0.1 -e JVM_XMS=256m -e JVM_XMX=512m -e JVM_XMN=128m "$nacos"
podman image inspect --format '{{.Id}}' "$nacos" "$image"
podman run --rm --pod "$pod" --entrypoint /live.test "$image" \
  -test.v -test.timeout=135s -test.run='^TestLiveNacosReady$'
podman run -d --pod "$pod" --name "$name-java" "$image"
podman run --rm --pod "$pod" -e GGO_NACOS_LIVE=1 --entrypoint /live.test "$image" \
  -test.v -test.timeout=5m -test.run='^TestLive(NacosJavaInterop|RelayContract)$'
