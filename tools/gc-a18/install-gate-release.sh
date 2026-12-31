#!/usr/bin/env bash
set -euo pipefail

version="${RK_GATE_VERSION:-0.6.45}"
export RK_GATE_VERSION="$version"
case "${RUNNER_OS}/${RUNNER_ARCH:-X64}" in
  Linux/X64) archive="rustright-${version}-linux-x86_64.tar.gz"
    digest=37495d7334211c64b276de79b3b6a99d697df081b88291e1d89626b62a500518 ;;
  Linux/ARM64) archive="rustright-${version}-linux-arm64.tar.gz"
    digest=00599b27abee7ca3f98e276321d68272eb3dfb90e9750639fcee6c46bcbb5788 ;;
  macOS/X64) archive="rustright-${version}-macos-x86_64.tar.gz"
    digest=892c4f5de200f20e0a3e224ce55b28b8c1ff2c05fe779dd4dddd2ef5b62603ba ;;
  macOS/ARM64) archive="rustright-${version}-macos-arm64.tar.gz"
    digest=7363728f757dac75ff960f4f1dfe5f81d1372152b1766a91d41daaed40815098 ;;
  Windows/X64) archive="rustright-${version}-windows-x86_64.zip"
    digest=2cb274a689b1dbe1e640d0a28c443c5472296401620aebfc57e68c96e258b695 ;;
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
"$RUNNER_TEMP/gate-bin/gate$exe" version --json | node -e 'let x="";process.stdin.on("data",d=>x+=d).on("end",()=>{let v=JSON.parse(x);if(v.commit!=="ff5401043fcacee0b5b898db087531a71f8eb11b"||v.version!==process.env.RK_GATE_VERSION||v.status!=="complete")process.exit(1)})'
