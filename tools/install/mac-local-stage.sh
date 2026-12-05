#!/bin/bash
# Local-first Mac install (#96): take the broker, client, watchdog and installer binaries from the gate's compile output for HEAD, bundle, Developer ID
# sign, stage, approve, and write the cutover script. It never runs Cargo and never compiles. The binaries it signs are the bytes
# `rightkit-gate --to compile` built for the commit at HEAD (through the broker; outside it only under Adrian's recorded exception, still through
# the gate): `rustright-install gate-output` finds them and refuses unless the gate's receipt for HEAD shows check and compile ok and the recorded output still stands.
# No Node is needed for that check. Node is needed only over ssh, by RightKit's signing agent shim below.
# Runs from a desktop session or over ssh. Over ssh the login keychain is closed to codesign (errSecInternalComponent), so signing goes
# to RightKit's signing agent in the desktop session (rightkit packages/release/codesign-shim.mjs), which signs only under its roots
# (/Volumes/D/claude, the managed root /Volumes/D/.rightkit-managed, /tmp): the scratch dir must lie under one of them. The cutover
# script it writes can then run from anywhere.
# Usage: mac-local-stage.sh <scratch dir>
set -euo pipefail
[ $# -eq 1 ] || { echo "usage: mac-local-stage.sh <scratch dir>" >&2; exit 2; }
mkdir -p "$1"
S=$(cd "$1" && pwd -P)
REPO=/Volumes/D/claude/rustright
# The account's home from the user database, never from the environment, as the installer itself reads it (managed_roots.rs account_home). A session whose HOME
# is another folder (an agent profile home) would name a control root the installer does not take for the host's own, stage beside a runtime the live broker
# does not run from, and aim the cutover at a launchd entry that does not exist.
if ! HOME=$(python3 -c 'import os,pwd;print(pwd.getpwuid(os.getuid()).pw_dir)'); then echo "cannot read the account's home directory from the user database" >&2; exit 2; fi
export HOME
ACCOUNT_UID=$(id -u)
# The managed-roots contract (Adrian, 2026-11-04): the broker's data is RustRight's. The control root is RustRight/build-control and the data root /Volumes/D/.rustright; a host
# that has not run `cutover --migrate-managed-roots` still has RightKit/build-control and /Volumes/D/.rightkit-managed, and this script follows what the host has.
NEW_C="$HOME/Library/Application Support/RustRight/build-control"
NEW_DATA=/Volumes/D/.rustright
C="$NEW_C"
[ -d "$C" ] || C="$HOME/Library/Application Support/RightKit/build-control"
DATA="$NEW_DATA"
# RightKit's gate root: the gate's pin of this host's broker lives there (pins/broker-darwin.json) before and after the managed-roots migration.
GATE_ROOT=/Volumes/D/.rightkit-managed
if [ ! -d "$DATA/build-control" ] && [ -d /Volumes/D/.rightkit-managed/rightkit-build-control ]; then DATA=/Volumes/D/.rightkit-managed; fi
# The enrolled signing certificate's name. The team, bundle identifier and designated requirement the signed bundle must show come from the installer's
# `expected-identity`, the one canonical source, and the name is checked against that team. The watchdog is a loose executable beside the bundle with its
# own identifier; the installer does not read it back, so this script checks it after signing.
IDENTITY="Developer ID Application: Adrian D'souza (6KLGD3LLKF)"
WATCHDOG_ID=dev.rightkit.rustright-watchdog
export PATH="$DATA/agent-bin:/opt/homebrew/bin:$PATH"
if [ -n "${SSH_CONNECTION:-}" ]; then
  command -v node >/dev/null || { echo "node is not on PATH; RightKit's signing agent shim (codesign-shim.mjs) needs it over ssh" >&2; exit 2; }
  SHIM="$S/.codesign-shim"; mkdir -p "$SHIM"
  cat > "$SHIM/codesign" <<'SHIM_EOF'
#!/bin/sh
# Signing goes to the RightKit signing agent (desktop session keychain); verify and display need no identity and run the system codesign.
# --strict is a verify option; the agent refuses it on --sign, so it is dropped there only.
case " $* " in *" --sign "*|*" -s "*) sign=1 ;; *) sign=0 ;; esac
[ "$sign" = 1 ] || exec /usr/bin/codesign "$@"
for a in "$@"; do shift; [ "$a" = "--strict" ] || set -- "$@" "$a"; done
exec node /Volumes/D/claude/rightkit/packages/release/codesign-shim.mjs "$@"
SHIM_EOF
  chmod +x "$SHIM/codesign"
  export PATH="$SHIM:$PATH"
fi
# The host has two broker entries that alternate between cutovers (interface item 22). The live runtime's manifest names the one it runs now; the cutover
# is aimed at it (the installer takes either entry of the pair and starts a handover under the other).
# No manifest at the final runtime path is a host before its first install there: the first entry. A manifest that is there and cannot be read stops the stage:
# a guessed entry would aim the cutover at the entry the live broker does not run under.
LIVE_MANIFEST="$HOME/Library/Application Support/RustRight/runtime/runtime-manifest.json"
if [ -e "$LIVE_MANIFEST" ]; then
  LIVE_ENTRY=$(python3 -c "import json,sys;print(json.load(open(sys.argv[1])).get('liveEntry') or 'dev.rustright.broker')" "$LIVE_MANIFEST") || { echo "the live runtime's manifest cannot be read: $LIVE_MANIFEST; nothing was staged" >&2; exit 2; }
else
  LIVE_ENTRY=dev.rustright.broker
fi
cd "$REPO" || exit 2
[ -z "$(git status --porcelain)" ] || { echo "primary checkout is not clean" >&2; exit 2; }
FULL=$(git rev-parse HEAD); SH=${FULL:0:7}

# The check is the installer's own `gate-output` subcommand. Nothing is installed yet on a first run, so the installer that runs it is the one in the gate's compile
# output for HEAD, which the receipt names; gate-output then proves that file against the receipt like the other three binaries, and everything signed comes from
# its copy. RUSTRIGHT_INSTALL names another rustright-install (an earlier verified install) to run the check instead.
CHECKER=${RUSTRIGHT_INSTALL:-}
if [ -z "$CHECKER" ]; then
  RECEIPT="$(cd "$(git rev-parse --git-common-dir)" && pwd -P)/rightkit-gate/receipts/$FULL.json"
  CHECKER=$(python3 - "$RECEIPT" <<'PY' 2>/dev/null
import json, os, sys
rows = json.load(open(sys.argv[1]))["stages"]["compile"]["outputs"]["binaries"]
print(next(os.path.join(r["dir"], r["path"]) for r in rows if r.get("name") == "rustright-install"))
PY
  ) || CHECKER=
fi
[ -n "$CHECKER" ] && [ -x "$CHECKER" ] || { echo "no gate compile output vouched for HEAD $SH: the gate receipt names no rustright-install to run the check (run rightkit-gate --to compile in $REPO, then rerun this, or set RUSTRIGHT_INSTALL)" >&2; exit 2; }

# The gate's compile output for HEAD, checked against its receipt and copied out (gate-bin) so later writes to the output cannot change what is signed.
G="$S/gate-bin-$SH"
rm -rf "$G"
GATE=$("$CHECKER" gate-output --repo "$REPO" --bins rustright-broker,rustright,rustright-watchdog,rustright-install --copy-to "$G") || { echo "no gate compile output vouched for HEAD $SH: run rightkit-gate --to compile in $REPO, then rerun this" >&2; exit 2; }
gate_value() { local line; while IFS= read -r line; do [[ "$line" == "$1="* ]] && { printf '%s\n' "${line#*=}"; return 0; }; done <<<"$GATE"; return 1; }
GATE_COMMIT=$(gate_value commit) || { echo "gate-output reported no commit" >&2; exit 2; }
[ "$GATE_COMMIT" = "$FULL" ] || { echo "gate-output vouched for $GATE_COMMIT, HEAD is $FULL" >&2; exit 2; }
GATE_BROKER_SHA=$(gate_value sha256.rustright-broker) || { echo "gate-output reported no rustright-broker digest" >&2; exit 2; }
GATE_CLIENT_SHA=$(gate_value sha256.rustright) || { echo "gate-output reported no rustright digest" >&2; exit 2; }
GATE_WATCHDOG_SHA=$(gate_value sha256.rustright-watchdog) || { echo "gate-output reported no rustright-watchdog digest" >&2; exit 2; }
GATE_INSTALL_SHA=$(gate_value sha256.rustright-install) || { echo "gate-output reported no rustright-install digest" >&2; exit 2; }
echo "gate compile: receipt=$(gate_value receipt) executor=$(gate_value executor) exception=$(gate_value exception) outputs=$(gate_value outputs.digest)"
echo "gate compile: rustright-broker=$GATE_BROKER_SHA rustright=$GATE_CLIENT_SHA rustright-watchdog=$GATE_WATCHDOG_SHA rustright-install=$GATE_INSTALL_SHA"
BIN="$G"

D="$S/local-$SH"; A="$D/RustRight Broker.app"
EXPECTED=$("$BIN/rustright-install" expected-identity) || { echo "the installer printed no expected identity" >&2; exit 2; }
expected_value() { local line; while IFS= read -r line; do [[ "$line" == "$1="* ]] && { printf '%s\n' "${line#*=}"; return 0; }; done <<<"$EXPECTED"; return 1; }
EXPECTED_TEAM=$(expected_value team) || { echo "the installer's expected identity is incomplete" >&2; exit 2; }
EXPECTED_BUNDLE_ID=$(expected_value bundle.identifier) || { echo "the installer's expected identity is incomplete" >&2; exit 2; }
EXPECTED_BUNDLE_REQ=$(expected_value bundle.requirement) || { echo "the installer's expected identity is incomplete" >&2; exit 2; }
[[ -n "$EXPECTED_TEAM" && -n "$EXPECTED_BUNDLE_ID" && -n "$EXPECTED_BUNDLE_REQ" ]] || { echo "the installer's expected identity has an empty value" >&2; exit 2; }
[[ "$IDENTITY" == *"($EXPECTED_TEAM)" ]] || { echo "signing identity: its team is not the canonical team $EXPECTED_TEAM" >&2; exit 2; }
rm -rf "$D" && mkdir -p "$D"
"$BIN/rustright-install" bundle --broker-binary "$BIN/rustright-broker" --version "rustright-$SH" --out "$A" --apply
mkdir -p "$A/Contents/Helpers"
cp "$BIN/rustright" "$BIN/rustright-install" "$A/Contents/Helpers/"
# The watchdog stays outside the bundle: the deep signature of the bundle would re-sign it under the wrong identifier.
W="$D/rustright-watchdog"
cp "$BIN/rustright-watchdog" "$W"
# Nothing is signed that is not the gate's compiled bytes: the bundle's three executables and the loose watchdog are compared with the digests taken from the gate's output.
same_as_gate() {
  local got
  got=$(shasum -a 256 "$1" | cut -d' ' -f1)
  [ "$got" = "$2" ] || { echo "$1 is not the gate's compiled bytes (sha256 $got, gate $2); nothing was signed" >&2; exit 2; }
}
same_as_gate "$A/Contents/MacOS/rustright-broker" "$GATE_BROKER_SHA"
same_as_gate "$A/Contents/Helpers/rustright" "$GATE_CLIENT_SHA"
same_as_gate "$A/Contents/Helpers/rustright-install" "$GATE_INSTALL_SHA"
same_as_gate "$W" "$GATE_WATCHDOG_SHA"
codesign --force --deep --options runtime --timestamp --sign "$IDENTITY" "$A"
# The OS proves the signature valid and the canonical designated requirement satisfied; the installer's stage compares the whole printed requirement again.
codesign --verify --deep --strict "-R=$EXPECTED_BUNDLE_REQ" "$A"
SIGNATURE=$'\n'$(codesign -dv --verbose=2 "$A" 2>&1)$'\n'
[[ "$SIGNATURE" == *$'\nIdentifier='"$EXPECTED_BUNDLE_ID"$'\n'* ]] || { echo "bundle identifier is not $EXPECTED_BUNDLE_ID" >&2; exit 2; }
[[ "$SIGNATURE" == *$'\nTeamIdentifier='"$EXPECTED_TEAM"$'\n'* ]] || { echo "team identifier is not $EXPECTED_TEAM" >&2; exit 2; }
# The watchdog: same identity and hardened runtime as the bundle, its own identifier. Its digest is pinned after signing, as the broker's and the client's are.
codesign --force --options runtime --timestamp --sign "$IDENTITY" --identifier "$WATCHDOG_ID" "$W"
codesign --verify --strict "$W"
WATCHDOG_SIGNATURE=$'\n'$(codesign -dv --verbose=2 "$W" 2>&1)$'\n'
[[ "$WATCHDOG_SIGNATURE" == *$'\nIdentifier='"$WATCHDOG_ID"$'\n'* ]] || { echo "watchdog identifier is not $WATCHDOG_ID" >&2; exit 2; }
[[ "$WATCHDOG_SIGNATURE" == *$'\nTeamIdentifier='"$EXPECTED_TEAM"$'\n'* ]] || { echo "watchdog team identifier is not $EXPECTED_TEAM" >&2; exit 2; }
[[ "$WATCHDOG_SIGNATURE" == *"flags="*"(runtime)"* ]] || { echo "watchdog is not signed with the hardened runtime" >&2; exit 2; }
RI="$A/Contents/Helpers/rustright-install"
BS=$(shasum -a 256 "$A/Contents/MacOS/rustright-broker" | cut -d' ' -f1)
CS=$(shasum -a 256 "$A/Contents/Helpers/rustright" | cut -d' ' -f1)
WS=$(shasum -a 256 "$W" | cut -d' ' -f1)
OUT=$("$RI" stage --control-root "$C" --source-checkout "$REPO" --commit "$FULL" --version "rustright-$SH" --broker-bundle "$A" --broker-sha256 "$BS" --client-binary "$A/Contents/Helpers/rustright" --client-sha256 "$CS" --watchdog-binary "$W" --watchdog-sha256 "$WS" --apply)
ST=$(printf '%s\n' "$OUT" | sed -E 's/^staged (.*) \((reused|version) .*/\1/')
"$RI" approve --control-root "$C" --staged "$ST" --commit "$FULL" --approved-by "$(id -un) ran tools/install/mac-local-stage.sh for rustright-$SH" --approved-at "$(date -u +%Y-%m-%dT%H:%M:%S.000Z)" --apply >/dev/null
cat > "$S/mac-cutover-$SH.sh" <<EOF
#!/bin/bash
# Extra arguments pass through: --apply, and --config-next <absolute candidate config file> when the trusted-gate pin changed shape.
"$RI" cutover --platform darwin --control-root "$C" --config "$C/config.json" --external-root $DATA --source-revision $FULL --source-checkout $REPO --version rustright-$SH --label $LIVE_ENTRY --uid $ACCOUNT_UID --endpoint "$C/broker.sock" --plist $HOME/Library/LaunchAgents/$LIVE_ENTRY.plist --health-workspace /Volumes/D/claude/cutright --broker-bundle "$A" --client-binary "$A/Contents/Helpers/rustright" --watchdog-binary "$W" --broker-sha256 $BS --client-sha256 $CS --watchdog-sha256 $WS --drain-timeout-ms 1800000 --timeout-ms 600000 --preflight-timeout-ms 240000 --agent-bin "$C/agent-bin" "\$@"
rc=\$?
[ \$rc -eq 0 ] || exit \$rc
case " \$* " in *" --apply "*) ;; *) exit 0 ;; esac
# The cutover committed. The gate's pin of this host's broker is rotated here, in the same script: left to a second command it was skipped after the
# cutovers of 2026-11-03 and 2026-11-09. Exit 5 is a rotated pin plus a list of snapshot leases whose process is gone: a report, judged by hand.
# Any other failure exits 7: the broker IS installed, only the pin is not rotated; run the printed command, never the cutover again.
"$RI" post-cutover after --platform darwin --data-root $GATE_ROOT --lease-root $DATA --control-root "$C" --apply
prc=\$?
case \$prc in
  0|5) exit 0 ;;
  *) echo "cutover committed and the new broker is installed; the gate's broker pin was NOT rotated (post-cutover exit \$prc). Rerun only this: \"$RI\" post-cutover after --platform darwin --data-root $GATE_ROOT --lease-root $DATA --control-root \"$C\" --apply" >&2; exit 7 ;;
esac
EOF
chmod +x "$S/mac-cutover-$SH.sh"
# The managed-roots migration, in one cutover (run it with the broker idle; add --apply): the roots named are the NEW ones, the approval stays where it is (the old control root).
# It renames the entries the broker and the installer own, leaves /Volumes/D/.rightkit-managed/agent-bin as a link to the new agent-bin, and keeps RightKit's data where it is.
cat > "$S/mac-migrate-managed-roots-$SH.sh" <<EOF
#!/bin/bash
"$RI" cutover --platform darwin --migrate-managed-roots --control-root "$NEW_C" --config "$NEW_C/config.json" --external-root $NEW_DATA --source-revision $FULL --source-checkout $REPO --version rustright-$SH --label dev.rustright.broker --uid $ACCOUNT_UID --endpoint "$NEW_C/broker.sock" --plist $HOME/Library/LaunchAgents/dev.rustright.broker.plist --health-workspace /Volumes/D/claude/cutright --broker-bundle "$A" --client-binary "$A/Contents/Helpers/rustright" --watchdog-binary "$W" --broker-sha256 $BS --client-sha256 $CS --watchdog-sha256 $WS --drain-timeout-ms 1800000 --timeout-ms 600000 --preflight-timeout-ms 240000 --agent-bin "$NEW_C/agent-bin" "\$@"
EOF
chmod +x "$S/mac-migrate-managed-roots-$SH.sh"
echo "staged=$ST"
echo "cutover=$S/mac-cutover-$SH.sh"
echo "migrate-managed-roots=$S/mac-migrate-managed-roots-$SH.sh"
python3 "$REPO/tools/rehearse.py" --candidate "$ST" --timeout-s 300 2>&1 | tail -1
