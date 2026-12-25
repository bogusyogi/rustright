#!/usr/bin/env bash
# The whole build comparison on a Mac that is thrown away afterwards. usage: hosted-mac.sh EMPTY_FOLDER
# It needs git, python3 and rustup, reads two public repositories, and uploads nothing. Its result holds for that one machine.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)" # both are absolute before the folder changes
mkdir -p "$1"; work="$(cd "$1" && pwd -P)"
[ -z "$(ls -A "$work")" ] || { echo "hosted-mac: $work is not empty" >&2; exit 2; }
cd "$work"
export DISPOSABLE_MACHINE=yes
git clone -q https://github.com/bogusyogi/rightkit.git rightkit
git -C rightkit checkout -q --detach 249ef8fd7e3980ed4626cc230205dd7278f269ef
rustup toolchain install 1.100.1 --profile minimal
export RUSTUP_TOOLCHAIN=1.100.1
sysctl -n machdep.cpu.brand_string hw.ncpu hw.memsize; rustc -vV; cargo -V
echo "== both old faults, with real Cargo"; python3 "$here/joint.py" witness "$work/witness"
cargo fetch --locked --manifest-path rightkit/Cargo.toml # no time below is the network's
echo "== an empty folder for each way, then three rounds with the ten roots touched"
python3 "$here/joint.py" time "$work/rightkit" "$work/out" \
  rightkit-voice-commands rightkit-models:rightapps rightkit-bench rightkit-content-views rightkit-reddit-reader \
  rightkit-local-gen rightkit-i18n rightkit-vault-cli:client rightkit-mpv rightkit-agent-demo --cold --rounds 3
echo "every command, unit and time: $work/out/rows.json"
