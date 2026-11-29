#!/usr/bin/env bash
# Builds the release archives for this fork: soft for darwin, linux and
# windows on amd64 and arm64, without cgo, each packed with LICENSE and
# README.md, plus checksums.txt. The names match every earlier release, so
# don't change them.
#
#   scripts/release-build.sh v0.15.0 dist
#
# The release workflow (.github/workflows/release.yml) runs this on a tag
# push; it runs the same way by hand.
set -euo pipefail

version=${1:?usage: release-build.sh vX.Y.Z OUTDIR}
out=${2:?usage: release-build.sh vX.Y.Z OUTDIR}
case $version in v*) ;; *) echo "version must start with v: $version" >&2; exit 2 ;; esac

root=$(cd "$(dirname "$0")/.." && pwd)
sha=$(git -C "$root" rev-parse HEAD)
mkdir -p "$out"
out=$(cd "$out" && pwd)

for os in darwin linux windows; do
  for arch in amd64 arm64; do
    name="soft-serve_${version#v}_${os}_${arch}"
    bin=soft
    [ "$os" = windows ] && bin=soft.exe
    rm -rf "${out:?}/$name"
    mkdir -p "$out/$name"
    (cd "$root" && CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
      -ldflags "-s -w -X main.Version=$version -X main.CommitSHA=$sha" \
      -o "$out/$name/$bin" ./cmd/soft)
    cp "$root/LICENSE" "$root/README.md" "$out/$name/"
    if [ "$os" = windows ]; then
      (cd "$out" && rm -f "$name.zip" && zip -qr "$name.zip" "$name")
    else
      (cd "$out" && tar czf "$name.tar.gz" "$name")
    fi
    rm -rf "${out:?}/$name"
    echo "built $name"
  done
done

(cd "$out" && shasum -a 256 soft-serve_*.tar.gz soft-serve_*.zip > checksums.txt)
echo "wrote $out/checksums.txt"
