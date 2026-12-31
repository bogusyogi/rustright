#!/usr/bin/env bash
set -euo pipefail

version="${RK_GATE_VERSION:-0.6.44}"
export RK_GATE_VERSION="$version"
case "${RUNNER_OS}/${RUNNER_ARCH:-X64}" in
  Linux/X64) archive="rustright-${version}-linux-x86_64.tar.gz"
    digest=07f7416d43c452cf381df49741cb461e1d934e7259b24a722ea5134cb76597c0 ;;
  Linux/ARM64) archive="rustright-${version}-linux-arm64.tar.gz"
    digest=a10577724a15763b6aad17728dd5e910f3c58636f9e93cddfe7c812832a37f6a ;;
  macOS/X64) archive="rustright-${version}-macos-x86_64.tar.gz"
    digest=c3ee423a09d1918d6dde0826049a500d2bc9689cfae22dd225dfafda78569856 ;;
  macOS/ARM64) archive="rustright-${version}-macos-arm64.tar.gz"
    digest=c200c3ce4c90d300eb2787b13924165bea8cba225dd8161e7c4a56532a94707c ;;
  Windows/X64) archive="rustright-${version}-windows-x86_64.zip"
    digest=551af39b1b27bd87a1be3a94e1d6e334bb9b31aaee12f6fc9dcb15ea570a6e7b ;;
  *) echo "unsupported runner: ${RUNNER_OS}/${RUNNER_ARCH:-X64}" >&2; exit 2 ;;
esac

base="https://github.com/bogusyogi/rustright/releases/download/v${version}"
mkdir -p "$RUNNER_TEMP/gate-bin" "$RUNNER_TEMP/gate-release"
archive_path="$RUNNER_TEMP/gate-release/$archive"
verify() {
  node -e 'const fs = require("fs"), crypto = require("crypto");
    const hash = crypto.createHash("sha256").update(fs.readFileSync(process.argv[1])).digest("hex");
    if (hash !== process.argv[2]) process.exit(1)' "$archive_path" "$digest"
}
if [[ ! -f "$archive_path" ]] || ! verify; then
  curl --fail --location --retry 3 --silent --show-error "$base/$archive" -o "$archive_path"
  verify || { echo "Gate release checksum mismatch" >&2; exit 1; }
fi
unpacked=$(mktemp -d "$RUNNER_TEMP/gate-unpack.XXXXXXXX")
if [[ "$archive" == *.zip ]]; then
  # Use Windows' bsdtar explicitly. Git Bash may lack unzip or ship GNU tar.
  "$(cygpath -u "$SYSTEMROOT")/System32/tar.exe" -xf "$archive_path" -C "$unpacked"
else
  mkdir -p "$unpacked"
  tar -xzf "$archive_path" -C "$unpacked"
fi
if [[ "$RUNNER_OS" == Windows ]]; then
  cp "$unpacked/bin/gate.exe" "$RUNNER_TEMP/gate-bin/gate.exe"
else
  cp "$unpacked/bin/gate" "$RUNNER_TEMP/gate-bin/gate"
  chmod 755 "$RUNNER_TEMP/gate-bin/gate"
fi
exe=""; [[ "$RUNNER_OS" == Windows ]] && exe=".exe"
test -x "$RUNNER_TEMP/gate-bin/gate$exe"
"$RUNNER_TEMP/gate-bin/gate$exe" version --json | node -e 'let x="";process.stdin.on("data",d=>x+=d).on("end",()=>{let v=JSON.parse(x);if(v.commit!=="46e4f5056d5e81cba30ae46b96910313402ba613"||v.version!==process.env.RK_GATE_VERSION||v.status!=="complete")process.exit(1)})'
