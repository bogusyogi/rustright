#!/bin/sh
set -eu
[ "${GITHUB_ACTIONS-}" = true ] && [ "${RUNNER_ENVIRONMENT-}" = github-hosted ] &&
  [ "${GITHUB_REPOSITORY-}" = bogusyogi/rustright ] && [ "$(uname -s)" = Linux ] &&
  [ "${GATE_WORKSPACE-}" = gate-release-natives ] || { echo "Use gate remote" >&2; exit 2; }
case "${GITHUB_WORKFLOW_REF-}" in
  bogusyogi/rustright/.github/workflows/consolidated-gate-qualification.yml@*) ;;
  *) exit 2 ;;
esac
commit=$1
[ "$commit" = "$GITHUB_SHA" ] && [ "$commit" = "$GATE_COMMIT" ] || exit 2
case "$commit" in *[!0-9a-f]*|'') exit 2;; esac
[ "${#commit}" -eq 40 ] || exit 2
cd ../src
case "${GATE_RELEASE_TARGET-}" in
  macos-arm64) export GOOS=darwin GOARCH=arm64 ;;
  macos-x86_64) export GOOS=darwin GOARCH=amd64 ;;
  linux-x86_64) export GOOS=linux GOARCH=amd64 ;;
  linux-arm64) export GOOS=linux GOARCH=arm64 ;;
  windows-x86_64) export GOOS=windows GOARCH=amd64 ;;
  *) exit 2 ;;
esac
exec go build -tags=gate_hosted -trimpath -buildvcs=false -ldflags "-X main.commit=$commit" -o "$GATE_TARGET_DIR/gate" .
