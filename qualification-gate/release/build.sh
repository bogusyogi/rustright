#!/bin/sh
set -eu
commit=$1
case "$commit" in *[!0-9a-f]*|'') exit 2;; esac
[ "${#commit}" -eq 40 ] || exit 2
cd ../src
case "${GATE_RELEASE_TARGET-}" in
  '') # Ordinary Gate runs build only the host native.
    GOOS=$(go env GOHOSTOS)
    GOARCH=$(go env GOHOSTARCH)
    export GOOS GOARCH
    ;;
  macos-arm64) export GOOS=darwin GOARCH=arm64 ;;
  macos-x86_64) export GOOS=darwin GOARCH=amd64 ;;
  linux-x86_64) export GOOS=linux GOARCH=amd64 ;;
  linux-arm64) export GOOS=linux GOARCH=arm64 ;;
  windows-x86_64) export GOOS=windows GOARCH=amd64 ;;
  *) exit 2 ;;
esac
exec go build -trimpath -buildvcs=false -ldflags "-X main.commit=$commit" -o "$GATE_TARGET_DIR/gate" .
