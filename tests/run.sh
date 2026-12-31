#!/bin/sh
# The built package against a real Docker, inside a throwaway container with no
# network of its own: Docker listens on its socket only, no port is opened.
#   ./build.sh && tests/run.sh BUSYBOX.tar      (a "docker save" of busybox:latest)
# TEST_HOST=user@host runs it there over SSH; TEST_WRAP goes before docker.
set -eu
cd "$(dirname "$0")/.."
busybox=${1:?the busybox image, from: docker save busybox:latest}
base=docker:29-dind
image=local/mos-lan-bridge-test
on() { # a command, here or on the test host
	if [ -n "${TEST_HOST:-}" ]; then ssh "$TEST_HOST" "${TEST_WRAP:-} $1"; else sh -c "${TEST_WRAP:-} $1"; fi
}
tmp=$(mktemp -d dist/run.XXXXXX)
trap 'rm -rf "$tmp"' EXIT
# The package of this version: dist keeps those of earlier builds too.
version=$(sed -n "s/^ *version: '\([0-9]*\.[0-9]*\.[0-9]*\)',$/\1/p" page/plugin.config.js)
cp "dist/lan-bridge-$version-1+mos-plugin_amd64.deb" "$tmp/p.deb"
cp "$busybox" "$tmp/busybox.tar"
cp tests/guest.sh functions "$tmp/"
printf 'FROM %s\nRUN apk add --no-cache iproute2 util-linux bash jq binutils xz coreutils >/dev/null\n' "$base" |
	on "docker build -q --memory=1500m --memory-swap=1500m -t $image - >/dev/null"
tar -C "$tmp" -c . | on "docker run --rm -i --privileged --network none --memory=1500m --memory-swap=1500m $image bash -c 'mkdir /in && tar x -C /in && exec bash /in/guest.sh'"
