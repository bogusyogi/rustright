#!/usr/bin/env bash
# Container-local acceptance harness for the real RustRight broker on Linux (RR-CLOUD-INSTALL, CLOUD-HR).
#
# NOT a production Linux installer. Production Linux builds go through the gate with no broker (BROKER-CONTRACT BR20/R2);
# this harness exists only so the box owner can run the real gate against an installed real broker inside one
# disposable container. It never touches the Mac/Dell service managers, holds no production credentials, copies no
# production keys, and installs no fake binary, fake service or toy app. See linux-acceptance.md.
#
# Usage: linux-acceptance.sh <install|start|readback|run|stop|status|uninstall> --prefix <abs dir> [options]
set -euo pipefail
umask 077
export LC_ALL=C
unset BASH_ENV ENV CDPATH

PROG="linux-acceptance"
SCHEMA_INSTALL="rustright.linux-acceptance-install/1"
SCHEMA_BROKER="rustright.linux-acceptance-broker/1"
MARKER_TEXT="rustright-linux-acceptance-prefix/1"
SYS_PATH="/usr/local/bin:/usr/bin:/bin"
START_TIMEOUT_S=60
STOP_TIMEOUT_S=45
STEP_TIMEOUT_S=120
REQUIRED_CAPS="snapshot-readonly-v1 stage-grant-v1 snapshot-adapter-v1"

die() { printf '%s: %s\n' "$PROG" "$*" >&2; exit 1; }
note() { printf '%s: %s\n' "$PROG" "$*" >&2; }
now_utc() { date -u +%Y-%m-%dT%H:%M:%SZ; }
stamp() { date -u +%Y%m%dT%H%M%SZ; }

need_cmd() {
  local c
  for c in "$@"; do
    command -v "$c" >/dev/null 2>&1 || die "required command not found: $c"
  done
}

is_hex() { # is_hex <value> <length>
  local v="$1" n="$2"
  [ "${#v}" -eq "$n" ] || return 1
  case "$v" in *[!0-9a-f]*) return 1 ;; esac
  return 0
}

sha_of() { sha256sum -- "$1" | cut -d' ' -f1; }

# One python helper (isolated mode: no cwd or user-site imports) for JSON and /proc work.
PY_LIB=$(cat <<'PY'
import json, os, sys

def die(msg, code=3):
    sys.stderr.write(msg + "\n")
    sys.exit(code)

def load(path):
    with open(path, "r", encoding="utf-8") as handle:
        return json.load(handle)

def find(node, key):
    if isinstance(node, dict):
        if key in node:
            return node
        for value in node.values():
            hit = find(value, key)
            if hit is not None:
                return hit
    elif isinstance(node, list):
        for value in node:
            hit = find(value, key)
            if hit is not None:
                return hit
    return None

def emit(value):
    if isinstance(value, str):
        print(value)
    else:
        print(json.dumps(value, sort_keys=True, separators=(",", ":")))

def proc_stat(pid):
    with open("/proc/%d/stat" % pid, "rb") as handle:
        raw = handle.read().decode("utf-8", "replace")
    return raw[raw.rindex(")") + 2:].split()

op = sys.argv[1]
if op == "get":
    cur = load(sys.argv[2])
    for part in sys.argv[3].split("."):
        if isinstance(cur, dict) and part in cur:
            cur = cur[part]
        else:
            die("missing " + sys.argv[3])
    emit(cur)
elif op == "find":
    holder = find(load(sys.argv[2]), sys.argv[3])
    if holder is None:
        die("missing key " + sys.argv[3])
    value = holder[sys.argv[3]]
    if len(sys.argv) > 4:
        if isinstance(value, dict) and sys.argv[4] in value:
            value = value[sys.argv[4]]
        else:
            die("missing " + sys.argv[3] + "." + sys.argv[4])
    emit(value)
elif op == "has-find":
    sys.exit(0 if find(load(sys.argv[2]), sys.argv[3]) is not None else 1)
elif op == "listhas":
    cur = load(sys.argv[2])
    for part in sys.argv[3].split("."):
        if isinstance(cur, dict) and part in cur:
            cur = cur[part]
        else:
            die("missing " + sys.argv[3])
    if not isinstance(cur, list):
        die("no list at " + sys.argv[3])
    have = set(str(item) for item in cur)
    missing = [item for item in sys.argv[4:] if item not in have]
    if missing:
        die("missing from " + sys.argv[3] + ": " + " ".join(missing))
elif op == "public-record":
    record = load(sys.argv[2])
    if not isinstance(record, dict):
        die("enrollment record is not an object")
    for key in record:
        lowered = str(key).lower()
        if "secret" in lowered or "private" in lowered or "seed" in lowered:
            die("enrollment record carries a secret-looking field: " + str(key))
elif op == "ident":
    pid = int(sys.argv[1 + 1])
    rest = proc_stat(pid)
    with open("/proc/%d/cmdline" % pid, "rb") as handle:
        cmd = [a.decode("utf-8", "replace") for a in handle.read().split(b"\0") if a]
    emit({
        "pid": pid,
        "state": rest[0],
        "sid": int(rest[3]),
        "startTicks": int(rest[19]),
        "uid": os.stat("/proc/%d" % pid).st_uid,
        "exe": os.readlink("/proc/%d/exe" % pid),
        "cmdline": cmd,
    })
elif op == "session-members":
    sid = int(sys.argv[2])
    members = []
    for name in os.listdir("/proc"):
        if not name.isdigit():
            continue
        try:
            rest = proc_stat(int(name))
        except (OSError, ValueError):
            continue
        if int(rest[3]) == sid and rest[0] != "Z":
            members.append(int(name))
    print(" ".join(str(p) for p in sorted(members)))
elif op == "sockowner":
    path, pid = sys.argv[2], int(sys.argv[3])
    inodes = set()
    with open("/proc/net/unix", "r", encoding="utf-8", errors="replace") as handle:
        next(handle)
        for line in handle:
            cols = line.split(None, 7)
            if len(cols) == 8 and cols[7].strip() == path:
                inodes.add(cols[6])
    if not inodes:
        die("no unix socket is bound at " + path, 4)
    held = set()
    for fd in os.listdir("/proc/%d/fd" % pid):
        try:
            target = os.readlink("/proc/%d/fd/%s" % (pid, fd))
        except OSError:
            continue
        if target.startswith("socket:[") and target.endswith("]"):
            held.add(target[8:-1])
    if not (inodes & held):
        die("the socket at " + path + " is not held by pid %d" % pid, 5)
elif op == "tree-digest":
    # Same function as rustright-install runtime.rs digest_tree: every regular file under DIR except
    # runtime-manifest.json, sorted by relative path; sha256 over name, NUL, bytes, NUL per file.
    import hashlib
    root = sys.argv[2]
    names = []
    for base, dirs, files in os.walk(root):
        for entry in dirs + files:
            if os.path.islink(os.path.join(base, entry)):
                die("runtime content must be regular files: " + os.path.join(base, entry))
        for entry in files:
            names.append(os.path.relpath(os.path.join(base, entry), root).replace(os.sep, "/"))
    names = sorted(n for n in names if n != "runtime-manifest.json")
    digest = hashlib.sha256()
    for name in names:
        with open(os.path.join(root, name), "rb") as handle:
            data = handle.read()
        digest.update(name.encode("utf-8") + b"\0" + data + b"\0")
    print(digest.hexdigest())
elif op == "agent-shims":
    # The agent shim set, written as rustright_cli::install::plan_shim_install plans it for a POSIX platform other than
    # darwin (crates/rustright-cli/src/install.rs:203-225: marker line, endpoint line, identity line, exec of the client),
    # then the ownership manifest last. Names are the product's shim_manifest links: INSTALLED_MANAGED_SHIMS + rustright.
    # The one value that is not the product's default is the endpoint: the product points it at <agent-bin>/../broker.sock,
    # which is not this socket when agent-bin sits in the data root, so the config's unixSocket is written instead.
    import hashlib
    directory, runner, endpoint = sys.argv[2], sys.argv[3], sys.argv[4]
    marker = "rustright.build-control.agent-shims.install.v1"
    guarantee = ("Installed Rust/Cargo shims & rustright resolve the fixed runtime directory, submit digest-bound "
                 "MANAGED_AGENT v2 requests only, & never spawn a real toolchain.")
    managed = ["cargo", "rustc", "rustdoc", "rustup"]
    client = "rustright"
    manifest_name = ".rightkit-managed-agent-shims.json"

    def quote(value):
        return "'" + value.replace("'", "'\\''") + "'"

    def put(name, data, mode):
        path = os.path.join(directory, name)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, mode)
        with os.fdopen(fd, "wb") as handle:
            handle.write(data)
        os.chmod(path, mode)
        return hashlib.sha256(data).hexdigest()

    endpoint_line = 'if [ -z "$RUSTRIGHT_BUILD_BROKER_SOCKET" ]; then export RUSTRIGHT_BUILD_BROKER_SOCKET=%s; fi\n' % quote(endpoint)
    files = {}
    for name in managed + [client]:
        if name == client:
            identity = "unset RUSTRIGHT_MANAGED_AGENT_SHIM RIGHTKIT_MANAGED_AGENT_SHIM\n"
        else:
            identity = "export RUSTRIGHT_MANAGED_AGENT_SHIM=%s\n" % quote(name)
        text = '#!/bin/sh\n# %s\n%s%sexec %s "$@"\n' % (marker, endpoint_line, identity, quote(runner))
        files[name] = put(name, text.encode("utf-8"), 0o755)
    ownership = {
        "schema": "rustright.build-control.agent-shims.v2", "installRoot": directory, "executable": "rustright",
        "pathPrecedence": "prepend", "links": managed + [client], "guarantee": guarantee, "marker": marker,
        "platform": "linux", "runtimeCurrent": os.path.dirname(runner), "nodePath": runner,
    }
    body = (json.dumps(ownership, indent=2, ensure_ascii=False) + "\n").encode("utf-8")
    emit({"files": files, "manifestName": manifest_name, "manifestSha256": put(manifest_name, body, 0o644)})
elif op == "check-agent-shims":
    # check-agent-shims INSTALL_MANIFEST AGENT_BIN_DIR: the directory holds exactly the recorded files, byte for byte.
    import hashlib, stat
    record = load(sys.argv[2]).get("agentBin")
    directory = sys.argv[3]
    if not isinstance(record, dict) or record.get("path") != directory:
        die("the install manifest records no agent-bin at " + directory)
    want = dict(record["files"])
    want[record["manifestName"]] = record["manifestSha256"]
    if not stat.S_ISDIR(os.lstat(directory).st_mode):
        die("agent-bin is not a directory: " + directory)
    have = sorted(os.listdir(directory))
    if have != sorted(want):
        die("agent-bin entries differ from the install manifest: have " + " ".join(have) + "; recorded " + " ".join(sorted(want)))
    for name in sorted(want):
        path = os.path.join(directory, name)
        info = os.lstat(path)
        if not stat.S_ISREG(info.st_mode):
            die("agent-bin entry is not a regular file: " + path)
        expected_mode = 0o644 if name == record["manifestName"] else 0o755
        if stat.S_IMODE(info.st_mode) != expected_mode:
            die("agent-bin entry mode is %o, recorded shape %o: %s" % (stat.S_IMODE(info.st_mode), expected_mode, path))
        with open(path, "rb") as handle:
            if hashlib.sha256(handle.read()).hexdigest() != want[name]:
                die("agent-bin entry differs from the install manifest: " + path)
elif op == "build":
    out = sys.argv[2]
    doc = {}
    for item in sys.argv[3:]:
        key, value = item.split("=", 1)
        if value.startswith("i:"):
            value = int(value[2:])
        elif value in ("b:true", "b:false"):
            value = value == "b:true"
        elif value.startswith("j:"):
            value = json.loads(value[2:])
        cur = doc
        parts = key.split(".")
        for part in parts[:-1]:
            cur = cur.setdefault(part, {})
        cur[parts[-1]] = value
    tmp = out + ".tmp"
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        json.dump(doc, handle, indent=2, sort_keys=True)
        handle.write("\n")
    os.replace(tmp, out)
else:
    die("unknown op " + op)
PY
)
pylib() { python3 -I -c "$PY_LIB" "$@"; }

# ---- prefix handling -------------------------------------------------------------------------------------------

PREFIX=""

validate_prefix_string() {
  local p="$1" base parent parent_real
  [ -n "$p" ] || die "--prefix is required"
  case "$p" in /*) ;; *) die "--prefix must be an absolute path" ;; esac
  case "$p" in */) die "--prefix must not end in a slash" ;; esac
  case "$p" in *//*|*/./*|*/../*|*/.|*/..) die "--prefix must be canonical (no empty, . or .. components)" ;; esac
  case "$p" in *[!A-Za-z0-9._/-]*) die "--prefix may only contain letters, digits, . _ - /" ;; esac
  base="${p##*/}"
  case "$base" in rustright-acc-?*) ;; *) die "the prefix directory name must start with rustright-acc- (owned-prefix rule); got: $base" ;; esac
  [ "${#p}" -le 60 ] || die "--prefix is too long (unix socket paths are limited to about 104 bytes); use at most 60 characters"
  parent="${p%/*}"
  [ -n "$parent" ] || die "--prefix must have a parent directory below /"
  [ -d "$parent" ] || die "parent directory does not exist: $parent"
  parent_real=$(cd "$parent" && pwd -P)
  [ "$parent_real" = "$parent" ] || die "the prefix's parent must not contain symbolic links (resolves to $parent_real)"
  [ "$(stat -c %u -- "$parent")" = "$(id -u)" ] || [ -w "$parent" ] || die "parent directory is not writable by this user: $parent"
}

require_owned_prefix() {
  validate_prefix_string "$PREFIX"
  [ -d "$PREFIX" ] && [ ! -L "$PREFIX" ] || die "no such prefix directory: $PREFIX"
  [ "$(stat -c %u -- "$PREFIX")" = "$(id -u)" ] || die "prefix is not owned by the current user: $PREFIX"
  [ -f "$PREFIX/.prefix-marker" ] && [ ! -L "$PREFIX/.prefix-marker" ] || die "prefix has no ownership marker; refusing to treat $PREFIX as owned"
  [ "$(cat -- "$PREFIX/.prefix-marker")" = "$MARKER_TEXT" ] || die "prefix marker mismatch; refusing to treat $PREFIX as owned"
}

under_prefix() { # under_prefix <path> <label>
  case "$1" in *..*) die "$2 must not contain '..': $1" ;; esac
  case "$1" in "$PREFIX"/*) ;; *) die "$2 must be inside the prefix $PREFIX: $1" ;; esac
}

set_paths() {
  # BIN is the installer's own live-runtime shape: <runtime root>/runtime holds both binaries and runtime-manifest.json
  # (rustright-config managed_roots.rs: live_runtime = <RUSTRIGHT_RUNTIME_ROOT>/runtime), with RUSTRIGHT_RUNTIME_ROOT=<prefix>.
  BIN="$PREFIX/runtime"; CONTROL="$PREFIX/control"; DATA="$PREFIX/data"; RUN="$PREFIX/run"
  LOGS="$PREFIX/logs"; EVID="$PREFIX/evidence"; RT_MANIFEST="$BIN/runtime-manifest.json"
  CONFIG="$CONTROL/config.json"; MANIFEST="$PREFIX/install-manifest.json"
  BROKER_BIN="$BIN/rustright-broker"; CLIENT_BIN="$BIN/rustright"
  BROKER_REC="$RUN/broker.json"
}

LOCK_HELD=0
take_lock() {
  mkdir -- "$PREFIX/.lock" 2>/dev/null || die "another $PROG command holds $PREFIX/.lock (remove it only if no such command is running)"
  printf '%s\n' "$$" >"$PREFIX/.lock/pid"
  LOCK_HELD=1
}
release_lock() {
  if [ "$LOCK_HELD" = 1 ]; then
    rm -rf --one-file-system -- "$PREFIX/.lock"
    LOCK_HELD=0
  fi
}

# ---- manifest and live-identity checks --------------------------------------------------------------------------

check_elf() { # check_elf <file> <label>
  [ "$(head -c 4 -- "$1" | od -An -tx1 | tr -d ' \n')" = "7f454c46" ] || die "$2 is not an ELF executable: $1"
}

check_source_binary() { # <path> <sha256> <label>
  local p="$1" want="$2" label="$3" got
  case "$p" in /*) ;; *) die "--$label-bin must be an absolute path" ;; esac
  [ -f "$p" ] && [ ! -L "$p" ] && [ -x "$p" ] || die "$label binary is not a regular executable file (symlinks refused): $p"
  check_elf "$p" "$label binary"
  got=$(sha_of "$p")
  [ "$got" = "$want" ] || die "$label binary digest $got does not equal the frozen candidate digest $want"
}

SOCK=""
EXT=""
load_install() {
  need_cmd sha256sum python3 stat readlink od head cut tr
  require_owned_prefix
  set_paths
  [ -f "$MANIFEST" ] && [ ! -L "$MANIFEST" ] || die "no install manifest: run install first"
  [ "$(cat -- "$PREFIX/install-manifest.sha256")" = "$(sha_of "$MANIFEST")  install-manifest.json" ] || die "install manifest digest does not match install-manifest.sha256"
  [ "$(pylib get "$MANIFEST" schema)" = "$SCHEMA_INSTALL" ] || die "unexpected install manifest schema"
  [ "$(pylib get "$MANIFEST" prefix)" = "$PREFIX" ] || die "install manifest names another prefix"
  check_elf "$BROKER_BIN" "installed broker"
  check_elf "$CLIENT_BIN" "installed client"
  [ "$(sha_of "$BROKER_BIN")" = "$(pylib get "$MANIFEST" binaries.broker.sha256)" ] || die "installed broker bytes differ from the install manifest"
  [ "$(sha_of "$CLIENT_BIN")" = "$(pylib get "$MANIFEST" binaries.client.sha256)" ] || die "installed client bytes differ from the install manifest"
  [ "$(sha_of "$CONFIG")" = "$(pylib get "$MANIFEST" config.sha256)" ] || die "installed config differs from the install manifest"
  [ -f "$RT_MANIFEST" ] && [ ! -L "$RT_MANIFEST" ] || die "runtime-manifest.json is missing beside the installed binaries"
  [ "$(sha_of "$RT_MANIFEST")" = "$(pylib get "$MANIFEST" runtimeManifest.sha256)" ] || die "runtime-manifest.json differs from the install manifest"
  [ "$(pylib get "$RT_MANIFEST" clientDigest)" = "$(sha_of "$CLIENT_BIN")" ] || die "runtime-manifest clientDigest does not equal the installed client bytes"
  [ "$(pylib get "$RT_MANIFEST" brokerDigest)" = "$(sha_of "$BROKER_BIN")" ] || die "runtime-manifest brokerDigest does not equal the installed broker bytes"
  [ "$(pylib tree-digest "$BIN")" = "$(pylib get "$RT_MANIFEST" contentDigest)" ] || die "runtime directory content differs from runtime-manifest contentDigest (an extra or changed file)"
  SOCK=$(pylib get "$MANIFEST" config.unixSocket)
  EXT=$(pylib get "$MANIFEST" config.externalRoot)
  # The broker puts <externalRoot>/agent-bin first on every job PATH (job_service/service.rs path_value), so a missing,
  # changed or extra entry there changes which cargo a nested build runs. It must be exactly what install recorded.
  pylib check-agent-shims "$MANIFEST" "$EXT/agent-bin" || die "the agent-bin shims differ from the install manifest (see above)"
}

# The environment of every installed-runtime process: installed runtime first on PATH, and the variables
# rustright-config reads (managed_roots.rs:200-215 BUILD_BROKER_SOCKET, :118-150 CONTROL_ROOT, DATA_ROOT, identity.rs:23 RUNTIME_ROOT).
# There is deliberately no RUSTRIGHT_BUILD_BROKER_CONFIG: the broker takes its config as argv[1] and the client does not read it.
runtime_env() { # runtime_env <extra path suffix, may be empty>
  printf '%s\n' "PATH=$BIN:$SYS_PATH$1" "RUSTRIGHT_RUNTIME_ROOT=$PREFIX" "RUSTRIGHT_CONTROL_ROOT=$CONTROL" \
    "RUSTRIGHT_DATA_ROOT=$EXT" "RUSTRIGHT_BUILD_BROKER_SOCKET=$SOCK"
}

client_env_run() { # client_env_run <timeout s> <cmd...>   (clean environment, installed runtime only)
  local t="$1"; shift
  local -a e=()
  mapfile -t e < <(runtime_env "")
  timeout --kill-after=5 "$t" env -i "${e[@]}" "$@"
}

# Proves the recorded broker process is alive, is the installed binary (digest of the running image), is the
# session leader recorded at start, and owns the configured socket. Sets LIVE_PID and LIVE_TICKS.
LIVE_PID=""; LIVE_TICKS=""
check_live() {
  local rec_pid rec_ticks rec_exe_sha rec_sid ident state exe now_sha
  [ -f "$BROKER_REC" ] || die "broker is not started (no $BROKER_REC)"
  [ "$(pylib get "$BROKER_REC" schema)" = "$SCHEMA_BROKER" ] || die "unexpected broker record schema"
  rec_pid=$(pylib get "$BROKER_REC" pid)
  rec_ticks=$(pylib get "$BROKER_REC" startTicks)
  rec_exe_sha=$(pylib get "$BROKER_REC" exeSha256)
  rec_sid=$(pylib get "$BROKER_REC" sid)
  ident=$(pylib ident "$rec_pid" 2>/dev/null) || die "recorded broker pid $rec_pid is not running"
  state=$(printf '%s' "$ident" | pylib_stdin state) || die "cannot read process state"
  [ "$state" != "Z" ] || die "recorded broker pid $rec_pid is a zombie"
  [ "$(printf '%s' "$ident" | pylib_stdin startTicks)" = "$rec_ticks" ] || die "pid $rec_pid now belongs to a different process (start time changed)"
  [ "$(printf '%s' "$ident" | pylib_stdin sid)" = "$rec_sid" ] || die "recorded broker session id changed"
  exe=$(printf '%s' "$ident" | pylib_stdin exe)
  [ "$exe" = "$BROKER_BIN" ] || die "running broker image is $exe, not the installed $BROKER_BIN"
  now_sha=$(sha_of "/proc/$rec_pid/exe")
  [ "$now_sha" = "$rec_exe_sha" ] || die "running broker image digest differs from the one recorded at start"
  [ "$now_sha" = "$(pylib get "$MANIFEST" binaries.broker.sha256)" ] || die "running broker image digest differs from the install manifest"
  pylib sockowner "$SOCK" "$rec_pid" || die "the configured socket is not served by the recorded broker"
  [ -S "$SOCK" ] || die "no socket file at $SOCK"
  LIVE_PID="$rec_pid"; LIVE_TICKS="$rec_ticks"
}

# Reads one field from a JSON object on stdin.
pylib_stdin() {
  python3 -I -c 'import json,sys
d=json.load(sys.stdin)
v=d[sys.argv[1]]
print(v if isinstance(v,str) else json.dumps(v,sort_keys=True,separators=(",",":")))' "$1"
}

# ---- install ---------------------------------------------------------------------------------------------------

CREATED=0
INSTALL_OK=0
install_cleanup() {
  if [ "$CREATED" = 1 ] && [ "$INSTALL_OK" != 1 ]; then
    note "install failed; removing the prefix this command created: $PREFIX"
    if [ -d "$PREFIX" ] && [ ! -L "$PREFIX" ] && [ -f "$PREFIX/.prefix-marker" ] && [ "$(cat -- "$PREFIX/.prefix-marker")" = "$MARKER_TEXT" ]; then
      rm -rf --one-file-system -- "$PREFIX"
    fi
  fi
}

cmd_install() {
  local broker_src="" client_src="" broker_sha="" client_sha="" revision="" config_src="" tree_clean="false"
  while [ $# -gt 0 ]; do
    case "$1" in
      --broker-bin) broker_src="${2:?}"; shift 2 ;;
      --client-bin) client_src="${2:?}"; shift 2 ;;
      --broker-sha256) broker_sha="${2:?}"; shift 2 ;;
      --client-sha256) client_sha="${2:?}"; shift 2 ;;
      --source-revision) revision="${2:?}"; shift 2 ;;
      --config) config_src="${2:?}"; shift 2 ;;
      --source-tree-clean) tree_clean="true"; shift ;;
      *) die "install: unknown option $1" ;;
    esac
  done
  [ -n "$broker_src" ] && [ -n "$client_src" ] && [ -n "$broker_sha" ] && [ -n "$client_sha" ] && [ -n "$revision" ] && [ -n "$config_src" ] \
    || die "install needs --broker-bin --client-bin --broker-sha256 --client-sha256 --source-revision --config"
  is_hex "$broker_sha" 64 || die "--broker-sha256 must be 64 lowercase hex digits"
  is_hex "$client_sha" 64 || die "--client-sha256 must be 64 lowercase hex digits"
  is_hex "$revision" 40 || die "--source-revision must be a full 40-digit commit id"
  need_cmd sha256sum python3 stat readlink od head cut tr timeout env install mkdir find id uname
  validate_prefix_string "$PREFIX"
  [ ! -e "$PREFIX" ] && [ ! -L "$PREFIX" ] || die "prefix already exists; this harness never installs over one (run uninstall first): $PREFIX"
  check_source_binary "$broker_src" "$broker_sha" broker
  check_source_binary "$client_src" "$client_sha" client
  case "$config_src" in /*) ;; *) die "--config must be an absolute path" ;; esac
  [ -f "$config_src" ] && [ ! -L "$config_src" ] || die "--config is not a regular file: $config_src"
  pylib get "$config_src" unixSocket >/dev/null 2>&1 || die "--config is not a JSON broker config with a top-level unixSocket"

  mkdir -m 700 -- "$PREFIX"
  CREATED=1
  trap install_cleanup EXIT
  printf '%s\n' "$MARKER_TEXT" >"$PREFIX/.prefix-marker"
  set_paths
  local d
  for d in "$BIN" "$CONTROL" "$DATA" "$RUN" "$LOGS" "$EVID"; do mkdir -m 700 -- "$d"; done

  # Same modes the installer's stage writes (runtime.rs write_binary 0555, write_manifest 0444).
  install -m 0555 -- "$broker_src" "$BROKER_BIN"
  install -m 0555 -- "$client_src" "$CLIENT_BIN"
  [ "$(sha_of "$BROKER_BIN")" = "$broker_sha" ] || die "installed broker bytes differ from the candidate digest after copy"
  [ "$(sha_of "$CLIENT_BIN")" = "$client_sha" ] || die "installed client bytes differ from the candidate digest after copy"

  # The broker and the client each read runtime-manifest.json beside their own executable
  # (rustright-broker server/broker.rs:312-315, rustright-cli runtime.rs:29-35); without one both fall back to the
  # unpackaged "source" identity, which would prove nothing about these digests. Same shape as rustright-install runtime.rs:194-210.
  local rt_version rt_content
  rt_version="rustright-${revision:0:7}"
  rt_content=$(pylib tree-digest "$BIN")
  pylib build "$RT_MANIFEST" \
    "schema=rustright.build-control.runtime.v2" "version=$rt_version" \
    "clientDigest=$client_sha" "brokerDigest=$broker_sha" \
    "sourceRevision=$revision" "sourceTreeClean=b:$tree_clean" "contentDigest=$rt_content" \
    "clientBinary.path=rustright" "clientBinary.sha256=$client_sha" "clientBinary.sizeBytes=i:$(stat -c %s -- "$CLIENT_BIN")" \
    "brokerBinary.path=rustright-broker" "brokerBinary.sha256=$broker_sha" "brokerBinary.sizeBytes=i:$(stat -c %s -- "$BROKER_BIN")"
  chmod 0444 -- "$RT_MANIFEST"

  install -m 0600 -- "$config_src" "$CONFIG"
  # Constraints come from rustright-config config.rs validate_broker_config (1397-1452): unixSocket, stateFile and
  # activationFencePath (required) lie inside the control root (broker.controlRoot, default externalRoot.path); receiptsDir
  # lies inside externalRoot.path. The harness requires the control root to be explicit and equal to <prefix>/control.
  local sock ext ctl fence state receipts trusted temp schema
  if schema=$(pylib get "$CONFIG" schemaVersion 2>/dev/null); then [ "$schema" = "2" ] || die "config schemaVersion must be 2"; fi
  ctl=$(pylib get "$CONFIG" broker.controlRoot 2>/dev/null) || die "config must set broker.controlRoot (to $CONTROL); without it the control root would be the external root"
  [ "$ctl" = "$CONTROL" ] || die "config broker.controlRoot must be $CONTROL, got $ctl"
  ext=$(pylib get "$CONFIG" broker.externalRoot.path 2>/dev/null) || die "config does not name broker.externalRoot.path"
  under_prefix "$ext" "config broker.externalRoot.path"
  case "$ext" in "$DATA"|"$DATA"/*) ;; *) die "config broker.externalRoot.path must be $DATA or inside it" ;; esac
  sock=$(pylib get "$CONFIG" unixSocket 2>/dev/null) || die "config does not name unixSocket"
  case "$sock" in "$CONTROL"/*) ;; *) die "config unixSocket must be inside $CONTROL" ;; esac
  case "$sock" in *..*) die "config unixSocket must not contain '..'" ;; esac
  [ "${#sock}" -le 100 ] || die "config unixSocket path is too long for a unix socket"
  fence=$(pylib get "$CONFIG" broker.activationFencePath 2>/dev/null) || die "config must set broker.activationFencePath (required by schemaVersion 2)"
  state=$(pylib get "$CONFIG" broker.stateFile 2>/dev/null) || die "config does not name broker.stateFile"
  receipts=$(pylib get "$CONFIG" broker.receiptsDir 2>/dev/null) || die "config does not name broker.receiptsDir"
  case "$fence" in "$CONTROL"/*) ;; *) die "config broker.activationFencePath must be inside $CONTROL" ;; esac
  case "$state" in "$CONTROL"/*) ;; *) die "config broker.stateFile must be inside $CONTROL" ;; esac
  case "$receipts" in "$ext"/*) ;; *) die "config broker.receiptsDir must be inside $ext" ;; esac
  case "$fence$state$receipts" in *..*) die "config paths must not contain '..'" ;; esac
  if temp=$(pylib get "$CONFIG" broker.tempRoot 2>/dev/null); then under_prefix "$temp" "config broker.tempRoot"; fi
  trusted="null"
  if pylib get "$CONFIG" admission.trustedEntry >/dev/null 2>&1; then
    trusted=$(pylib get "$CONFIG" admission.trustedEntry) || die "config admission.trustedEntry is unreadable"
  fi
  SOCK="$sock"; EXT="$ext"
  [ "$ext" = "$DATA" ] || { mkdir -p -- "$ext" && chmod 700 -- "$ext"; }

  note "generating the container-local attestation key (never printed; the enrollment record is public)"
  "$BROKER_BIN" --generate-attestation-key "$CONTROL" >"$EVID/attestation-enrollment.json" 2>"$EVID/attestation-enrollment.err" \
    || die "broker --generate-attestation-key failed (see $EVID/attestation-enrollment.err)"
  pylib public-record "$EVID/attestation-enrollment.json" || die "attestation enrollment output is not a public record"
  # Key location is <control root>/attestation/key.json (broker job_service/attestation.rs:15), written 0600.
  [ -f "$CONTROL/attestation/key.json" ] && [ "$(stat -c %a -- "$CONTROL/attestation/key.json")" = "600" ] || die "attestation key is missing or not mode 0600 at $CONTROL/attestation/key.json"
  if [ -n "$(find "$CONTROL" -xdev -type f -perm /077 -print -quit)" ]; then
    die "a file under the control root is group/world accessible after key generation"
  fi

  note "running the broker's own data-root probe on $ext"
  timeout --kill-after=5 "$STEP_TIMEOUT_S" "$BROKER_BIN" --probe-data-root "$ext" --probe-result "$EVID/data-root-probe.json" \
    >"$EVID/data-root-probe.out" 2>&1 || die "data-root probe failed (see $EVID/data-root-probe.json and .out)"

  local version
  version=$(client_env_run 30 "$CLIENT_BIN" --version) || die "installed client --version failed"
  case "$version" in "rustright "?*) ;; *) die "unexpected client --version output: $version" ;; esac

  # Agent shims in <externalRoot>/agent-bin, the directory the broker puts first on every job PATH (service.rs:822 agent_bin,
  # :1820 path_value). Production writes them in rustright-install (shims.rs), which has no Linux platform and is not part
  # of this harness, so the same text install.rs plans for non-darwin POSIX is written here (see pylib agent-shims).
  # Without them a cargo spawned inside a broker job (tauri build -> cargo) resolves to the real toolchain and runs outside
  # the broker. Placed after the data-root probe so the probe sees the data root as the broker will.
  local ab="$ext/agent-bin" ab_json ab_files ab_manifest_name ab_manifest_sha
  mkdir -m 755 -- "$ab"
  ab_json=$(pylib agent-shims "$ab" "$CLIENT_BIN" "$sock") || die "writing the agent shims failed"
  ab_files=$(printf '%s' "$ab_json" | pylib_stdin files)
  ab_manifest_name=$(printf '%s' "$ab_json" | pylib_stdin manifestName)
  ab_manifest_sha=$(printf '%s' "$ab_json" | pylib_stdin manifestSha256)
  note "agent shims written in $ab (cargo rustc rustdoc rustup rustright; endpoint $sock, runner $CLIENT_BIN)"

  local self_sha uid gid user container="false"
  self_sha=$(sha_of "${BASH_SOURCE[0]}")
  uid=$(id -u); gid=$(id -g); user=$(id -un 2>/dev/null || echo "uid-$uid")
  if [ -e /.dockerenv ] || [ -e /run/.containerenv ]; then container="true"; fi
  pylib build "$MANIFEST" \
    "schema=$SCHEMA_INSTALL" \
    "createdAt=$(now_utc)" \
    "nonProduction=b:true" \
    "purpose=container-local acceptance harness; not a shipped Linux installer; no production credentials" \
    "prefix=$PREFIX" \
    "paths.runtime=$BIN" "paths.control=$CONTROL" "paths.data=$DATA" "paths.run=$RUN" "paths.logs=$LOGS" "paths.evidence=$EVID" \
    "sourceRevision=$revision" \
    "binaries.broker.path=$BROKER_BIN" "binaries.broker.sha256=$broker_sha" "binaries.broker.sizeBytes=i:$(stat -c %s -- "$BROKER_BIN")" \
    "binaries.client.path=$CLIENT_BIN" "binaries.client.sha256=$client_sha" "binaries.client.sizeBytes=i:$(stat -c %s -- "$CLIENT_BIN")" \
    "binaries.client.version=$version" \
    "runtimeManifest.path=$RT_MANIFEST" "runtimeManifest.sha256=$(sha_of "$RT_MANIFEST")" "runtimeManifest.version=$rt_version" \
    "runtimeManifest.contentDigest=$rt_content" "runtimeManifest.sourceTreeClean=b:$tree_clean" \
    "binaries.broker.version=not reported by the broker binary (it has no version flag; identity is sourceRevision plus sha256)" \
    "config.path=$CONFIG" "config.sha256=$(sha_of "$CONFIG")" "config.unixSocket=$sock" "config.externalRoot=$ext" "config.controlRoot=$ctl" "config.trustedEntry=j:$trusted" \
    "agentBin.path=$ab" "agentBin.runner=$CLIENT_BIN" "agentBin.endpoint=$sock" "agentBin.files=j:$ab_files" \
    "agentBin.manifestName=$ab_manifest_name" "agentBin.manifestSha256=$ab_manifest_sha" \
    "agentBin.source=text of rustright-cli install.rs plan_shim_install for non-darwin POSIX; written by this harness (rustright-install has no Linux platform); endpoint is the config unixSocket" \
    "attestation.keyPath=$CONTROL/attestation/key.json" \
    "attestation.enrollmentPath=$EVID/attestation-enrollment.json" "attestation.enrollmentSha256=$(sha_of "$EVID/attestation-enrollment.json")" \
    "owner.uid=i:$uid" "owner.gid=i:$gid" "owner.user=$user" \
    "host.kernel=$(uname -sr)" "host.machine=$(uname -m)" "host.containerMarker=b:$container" \
    "harness.path=tools/install/linux-acceptance.sh" "harness.sha256=$self_sha"
  printf '%s  install-manifest.json\n' "$(sha_of "$MANIFEST")" >"$PREFIX/install-manifest.sha256"
  chmod 0444 -- "$MANIFEST" "$PREFIX/install-manifest.sha256"
  INSTALL_OK=1
  trap - EXIT
  note "installed under $PREFIX as uid $uid; client $version; source revision $revision"
  note "this is an install only: not started, not read back, not accepted"
}

# ---- start -----------------------------------------------------------------------------------------------------

cmd_start() {
  local extra_path="" name value
  local -a extra_env=()
  while [ $# -gt 0 ]; do
    case "$1" in
      --toolchain-path) value="${2:?}"; case "$value" in /*) ;; *) die "--toolchain-path must be absolute" ;; esac
        case "$value" in *:*|*[!A-Za-z0-9._/-]*) die "--toolchain-path holds one plain directory" ;; esac
        [ -d "$value" ] || die "--toolchain-path is not a directory: $value"
        extra_path="$extra_path:$value"; shift 2 ;;
      --env) value="${2:?}"; name="${value%%=*}"
        case "$name" in RUSTUP_HOME|CARGO_HOME|RUSTUP_TOOLCHAIN) ;; *) die "--env accepts only RUSTUP_HOME, CARGO_HOME, RUSTUP_TOOLCHAIN" ;; esac
        extra_env+=("$value"); shift 2 ;;
      --timeout-s) START_TIMEOUT_S="${2:?}"; shift 2 ;;
      *) die "start: unknown option $1" ;;
    esac
  done
  case "$START_TIMEOUT_S" in ''|*[!0-9]*) die "--timeout-s must be a whole number" ;; esac
  need_cmd setsid timeout env sleep tail sed
  load_install
  take_lock
  trap release_lock EXIT
  if [ -f "$BROKER_REC" ]; then
    # die exits the shell even inside an if-condition, so the probe runs in a subshell.
    if ( check_live ) >/dev/null 2>&1; then die "a broker is already running (pid $(pylib get "$BROKER_REC" pid)); stop it first"; fi
    die "stale broker record $BROKER_REC; run stop (it reports the state) before starting again"
  fi
  rm -f -- "$RUN/broker.launch.pid"
  local -a envargs=()
  mapfile -t envargs < <(runtime_env "$extra_path")
  if [ "${#extra_env[@]}" -gt 0 ]; then envargs+=("${extra_env[@]}"); fi
  note "starting the installed broker (config $CONFIG, socket $SOCK)"
  # shellcheck disable=SC2016 # the inner sh expands $$, $1 and $@, not this one
  setsid sh -c 'printf "%s\n" "$$" >"$1" && shift && exec "$@"' sh "$RUN/broker.launch.pid" \
    env -i "${envargs[@]}" "$BROKER_BIN" "$CONFIG" \
    </dev/null >>"$LOGS/broker.stdout.log" 2>>"$LOGS/broker.stderr.log" &
  local deadline=$((SECONDS + 10)) pid=""
  while [ "$SECONDS" -lt "$deadline" ]; do
    if [ -s "$RUN/broker.launch.pid" ]; then pid=$(cat -- "$RUN/broker.launch.pid"); break; fi
    sleep 0.2
  done
  [ -n "$pid" ] || die "the launcher did not report a pid within 10 s"
  case "$pid" in *[!0-9]*) die "launcher pid is not a number: $pid" ;; esac
  deadline=$((SECONDS + START_TIMEOUT_S))
  local up=0
  while [ "$SECONDS" -lt "$deadline" ]; do
    if ! pylib ident "$pid" >/dev/null 2>&1 || [ "$(pylib ident "$pid" | pylib_stdin state)" = "Z" ]; then
      tail -n 20 -- "$LOGS/broker.stderr.log" >&2 || true
      die "the broker exited during start (stderr tail above, full logs in $LOGS)"
    fi
    if [ -S "$SOCK" ] && pylib sockowner "$SOCK" "$pid" 2>/dev/null; then up=1; break; fi
    sleep 0.5
  done
  if [ "$up" != 1 ]; then
    tail -n 20 -- "$LOGS/broker.stderr.log" >&2 || true
    die "the broker did not serve $SOCK within ${START_TIMEOUT_S}s; it is still running as pid $pid (run stop)"
  fi
  local ident exe_sha
  ident=$(pylib ident "$pid")
  [ "$(printf '%s' "$ident" | pylib_stdin exe)" = "$BROKER_BIN" ] || die "the started process image is not the installed broker"
  [ "$(printf '%s' "$ident" | pylib_stdin sid)" = "$pid" ] || die "the broker is not its own session leader; cannot prove containment"
  exe_sha=$(sha_of "/proc/$pid/exe")
  [ "$exe_sha" = "$(pylib get "$MANIFEST" binaries.broker.sha256)" ] || die "the executing broker image digest differs from the install manifest"
  pylib build "$BROKER_REC" \
    "schema=$SCHEMA_BROKER" "startedAt=$(now_utc)" \
    "pid=i:$pid" "sid=i:$pid" "startTicks=i:$(printf '%s' "$ident" | pylib_stdin startTicks)" \
    "uid=i:$(printf '%s' "$ident" | pylib_stdin uid)" "exe=$BROKER_BIN" "exeSha256=$exe_sha" \
    "cmdline=j:$(printf '%s' "$ident" | pylib_stdin cmdline)" \
    "socket=$SOCK" "configSha256=$(sha_of "$CONFIG")" \
    "toolchainPath=${extra_path#:}" "extraEnvNames=j:$(printf '%s\n' "${extra_env[@]:-}" | sed 's/=.*//' | python3 -I -c 'import json,sys; print(json.dumps([l.strip() for l in sys.stdin if l.strip()]))')"
  rm -f -- "$RUN/broker.launch.pid"
  note "broker serving: pid $pid, image digest $exe_sha"
  note "started only: run readback before any claim"
}

# ---- readback --------------------------------------------------------------------------------------------------

cmd_readback() {
  local gate_entry=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --gate-entry) gate_entry="${2:?}"; shift 2 ;;
      *) die "readback: unknown option $1" ;;
    esac
  done
  need_cmd timeout env
  load_install
  check_live
  local ts doctor list_out version caps_ok pin_checked="false" pin_sha="" out
  ts=$(stamp)
  doctor="$EVID/doctor-$ts-$$.json"
  list_out="$EVID/list-$ts-$$.out"
  version=$(client_env_run 30 "$CLIENT_BIN" --version) || die "installed client --version failed"
  [ "$version" = "$(pylib get "$MANIFEST" binaries.client.version)" ] || die "client version changed since install: $version"
  client_env_run 30 "$CLIENT_BIN" doctor --json >"$doctor" 2>"$doctor.err" || die "rustright doctor --json failed (see $doctor.err)"
  # doctor.rs:103-105 healthy = broker.reachable && phase READY; :362-371 JSON keys broker.reachable, broker.phase, broker.capabilities.
  [ "$(pylib get "$doctor" broker.reachable)" = "true" ] || die "doctor reports the broker unreachable; see $doctor"
  [ "$(pylib get "$doctor" broker.phase)" = "READY" ] || die "doctor reports broker phase other than READY; see $doctor"
  # shellcheck disable=SC2086
  pylib listhas "$doctor" broker.capabilities $REQUIRED_CAPS || die "broker handshake lacks a required capability ($REQUIRED_CAPS); see $doctor"
  caps_ok="true"
  client_env_run 40 "$CLIENT_BIN" list >"$list_out" 2>&1 || die "rustright list failed (see $list_out)"
  if [ -n "$gate_entry" ]; then
    case "$gate_entry" in /*) ;; *) die "--gate-entry must be an absolute path" ;; esac
    [ -f "$gate_entry" ] || die "gate entry is not a file: $gate_entry"
    [ "$(pylib get "$MANIFEST" config.trustedEntry)" != "null" ] || die "the installed config pins no admission.trustedEntry; the gate cannot be admitted"
    [ "$(pylib get "$MANIFEST" config.trustedEntry.path)" = "$gate_entry" ] || die "admission.trustedEntry.path differs from --gate-entry"
    pin_sha=$(sha_of "$gate_entry")
    [ "$(pylib get "$MANIFEST" config.trustedEntry.sha256)" = "$pin_sha" ] || die "gate entry digest $pin_sha differs from admission.trustedEntry.sha256"
    pin_checked="true"
  else
    note "GATE PIN NOT CHECKED: no --gate-entry given (recorded as gatePinChecked=false)"
  fi
  [ "$(stat -c %a -- "$CONTROL/attestation/key.json")" = "600" ] || die "attestation key is no longer mode 0600"
  out="$EVID/readback-$ts-$$.json"
  pylib build "$out" \
    "schema=rustright.linux-acceptance-readback/1" "at=$(now_utc)" \
    "prefix=$PREFIX" "sourceRevision=$(pylib get "$MANIFEST" sourceRevision)" \
    "broker.pid=i:$LIVE_PID" "broker.startTicks=i:$LIVE_TICKS" \
    "broker.runningImageSha256=$(sha_of "/proc/$LIVE_PID/exe")" "broker.socket=$SOCK" "broker.socketOwnedByPid=b:true" \
    "client.path=$CLIENT_BIN" "client.sha256=$(sha_of "$CLIENT_BIN")" "client.version=$version" \
    "doctor.path=$doctor" "doctor.sha256=$(sha_of "$doctor")" "doctor.requiredCapabilitiesPresent=b:$caps_ok" \
    "list.path=$list_out" "gatePinChecked=b:$pin_checked" "gateEntrySha256=$pin_sha" \
    "agentBin.path=$EXT/agent-bin" "agentBin.files=j:$(pylib get "$MANIFEST" agentBin.files)" "agentBin.checkedAgainstManifest=b:true"
  note "READBACK OK: pid $LIVE_PID (start ticks $LIVE_TICKS), image and client digests equal the manifest, socket served by that pid; evidence $out"
  note "readback is evidence for root, not acceptance"
}

# ---- run (the real gate, or any real command, against the installed runtime) --------------------------------------

cmd_run() {
  local -a pass_names=() path_add=()
  local name
  while [ $# -gt 0 ]; do
    case "$1" in
      --pass) name="${2:?}"
        case "$name" in *[!A-Za-z0-9_]*|'') die "--pass takes a variable name" ;; esac
        case "$(printf '%s' "$name" | tr '[:lower:]' '[:upper:]')" in *KEY*|*TOKEN*|*SECRET*|*PASSWORD*|*CREDENTIAL*|*SIGN*|*CERT*) die "--pass refuses credential-looking names: $name" ;; esac
        pass_names+=("$name"); shift 2 ;;
      --path-append) case "${2:?}" in /*) ;; *) die "--path-append must be absolute" ;; esac
        case "$2" in *:*|*[!A-Za-z0-9._/-]*) die "--path-append holds one plain directory" ;; esac
        path_add+=("$2"); shift 2 ;;
      --) shift; break ;;
      *) die "run: unknown option $1 (put the command after --)" ;;
    esac
  done
  [ $# -gt 0 ] || die "run: no command given after --"
  need_cmd timeout env
  load_install
  check_live
  local before_pid="$LIVE_PID" before_ticks="$LIVE_TICKS" suffix="" n
  if [ "${#path_add[@]}" -gt 0 ]; then for n in "${path_add[@]}"; do suffix="$suffix:$n"; done; fi
  local -a envargs=()
  mapfile -t envargs < <(runtime_env "$suffix")
  if [ "${#pass_names[@]}" -gt 0 ]; then
    for n in "${pass_names[@]}"; do
      if [ -n "${!n+x}" ]; then envargs+=("$n=${!n}"); fi
    done
  fi
  local started rc=0
  started=$(now_utc)
  note "running under the installed runtime: $*"
  env -i "${envargs[@]}" "$@" || rc=$?
  check_live
  [ "$LIVE_PID" = "$before_pid" ] && [ "$LIVE_TICKS" = "$before_ticks" ] || die "the broker process changed during the command"
  pylib build "$EVID/run-$(stamp)-$$.json" \
    "schema=rustright.linux-acceptance-run/1" "startedAt=$started" "endedAt=$(now_utc)" \
    "argv=j:$(printf '%s\n' "$@" | python3 -I -c 'import json,sys; print(json.dumps([l.rstrip("\n") for l in sys.stdin]))')" \
    "exitCode=i:$rc" "broker.pid=i:$before_pid" "broker.startTicks=i:$before_ticks" "broker.survived=b:true" \
    "passedEnvNames=j:$(printf '%s\n' "${pass_names[@]:-}" | python3 -I -c 'import json,sys; print(json.dumps([l.strip() for l in sys.stdin if l.strip()]))')"
  note "command exited $rc; the same broker process (pid $before_pid) is still serving"
  return "$rc"
}

# ---- stop ------------------------------------------------------------------------------------------------------

cmd_stop() {
  local force=0
  while [ $# -gt 0 ]; do
    case "$1" in
      --force-kill) force=1; shift ;;
      --timeout-s) STOP_TIMEOUT_S="${2:?}"; shift 2 ;;
      *) die "stop: unknown option $1" ;;
    esac
  done
  case "$STOP_TIMEOUT_S" in ''|*[!0-9]*) die "--timeout-s must be a whole number" ;; esac
  need_cmd sleep kill
  load_install
  take_lock
  trap release_lock EXIT
  [ -f "$BROKER_REC" ] || { note "no broker record: nothing to stop"; return 0; }
  local pid ticks sid ident members
  pid=$(pylib get "$BROKER_REC" pid); ticks=$(pylib get "$BROKER_REC" startTicks); sid=$(pylib get "$BROKER_REC" sid)
  if ident=$(pylib ident "$pid" 2>/dev/null) && [ "$(printf '%s' "$ident" | pylib_stdin state)" != "Z" ]; then
    [ "$(printf '%s' "$ident" | pylib_stdin startTicks)" = "$ticks" ] || die "pid $pid now belongs to a different process; refusing to signal it"
    [ "$(printf '%s' "$ident" | pylib_stdin exe)" = "$BROKER_BIN" ] || die "pid $pid is not the installed broker; refusing to signal it"
    note "SIGTERM to broker pid $pid; waiting up to ${STOP_TIMEOUT_S}s"
    kill -TERM "$pid"
    local deadline=$((SECONDS + STOP_TIMEOUT_S)) gone=0
    while [ "$SECONDS" -lt "$deadline" ]; do
      if ! ident=$(pylib ident "$pid" 2>/dev/null) || [ "$(printf '%s' "$ident" | pylib_stdin state)" = "Z" ]; then gone=1; break; fi
      sleep 0.5
    done
    if [ "$gone" != 1 ]; then
      if [ "$force" = 1 ] && [ "$(printf '%s' "$ident" | pylib_stdin startTicks)" = "$ticks" ]; then
        note "broker did not exit within the bound; --force-kill: SIGKILL to verified pid $pid"
        kill -KILL "$pid" || true
        sleep 1
      else
        die "the broker did not exit within ${STOP_TIMEOUT_S}s of SIGTERM (BR2 shutdown bound violated); it was left running; evidence kept"
      fi
    fi
  else
    note "recorded broker pid $pid is already gone"
  fi
  members=$(pylib session-members "$sid")
  if [ -n "$members" ]; then
    if [ "$force" = 1 ]; then
      note "force-killing survivors of the broker session $sid: $members"
      # shellcheck disable=SC2086
      kill -KILL $members 2>/dev/null || true
      sleep 1
      members=$(pylib session-members "$sid")
    fi
    [ -z "$members" ] || die "processes survived the broker (session $sid): $members"
  fi
  pylib build "$EVID/stop-$(stamp)-$$.json" \
    "schema=rustright.linux-acceptance-stop/1" "at=$(now_utc)" "pid=i:$pid" "startTicks=i:$ticks" "sessionSurvivors=none" \
    "forceKill=b:$([ "$force" = 1 ] && echo true || echo false)" "socketFileRemained=b:$([ -e "$SOCK" ] && echo true || echo false)"
  rm -f -- "$BROKER_REC"
  note "broker stopped; no process of its session survives"
}

# ---- status ----------------------------------------------------------------------------------------------------

cmd_status() {
  load_install
  printf 'prefix: %s\nsourceRevision: %s\nbroker sha256: %s\nclient sha256: %s\nsocket: %s\n' \
    "$PREFIX" "$(pylib get "$MANIFEST" sourceRevision)" "$(pylib get "$MANIFEST" binaries.broker.sha256)" \
    "$(pylib get "$MANIFEST" binaries.client.sha256)" "$SOCK"
  if [ -f "$BROKER_REC" ] && ( check_live ) 2>/dev/null; then
    echo "broker: running and identity-verified"
  else
    echo "broker: not running (or identity not verified)"
  fi
}

# ---- uninstall -------------------------------------------------------------------------------------------------

cmd_uninstall() {
  local archive=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --archive-evidence) archive="${2:?}"; shift 2 ;;
      *) die "uninstall: unknown option $1" ;;
    esac
  done
  need_cmd rm cp mkdir
  require_owned_prefix
  set_paths
  if [ -f "$BROKER_REC" ]; then
    local pid sid members
    pid=$(pylib get "$BROKER_REC" pid); sid=$(pylib get "$BROKER_REC" sid)
    if pylib ident "$pid" >/dev/null 2>&1; then die "the broker (pid $pid) may still be running; run stop first"; fi
    members=$(pylib session-members "$sid")
    [ -z "$members" ] || die "processes of the broker session $sid are still alive: $members; run stop first"
  fi
  if [ -n "$archive" ]; then
    case "$archive" in /*) ;; *) die "--archive-evidence must be an absolute path" ;; esac
    case "$archive" in "$PREFIX"|"$PREFIX"/*) die "--archive-evidence must be outside the prefix" ;; esac
    [ ! -e "$archive" ] || die "--archive-evidence target already exists: $archive"
    mkdir -m 700 -- "$archive"
    cp -R --no-dereference -- "$EVID/." "$archive/"
    [ ! -f "$MANIFEST" ] || cp -- "$MANIFEST" "$PREFIX/install-manifest.sha256" "$archive/"
    [ ! -d "$LOGS" ] || cp -R --no-dereference -- "$LOGS" "$archive/logs"
    note "evidence copied to $archive"
  fi
  rm -rf --one-file-system -- "$PREFIX"
  [ ! -e "$PREFIX" ] || die "prefix still present after removal (a mount point inside it?): $PREFIX"
  note "removed owned prefix $PREFIX"
}

# ---- dispatch --------------------------------------------------------------------------------------------------

usage() {
  cat >&2 <<'EOF'
usage: linux-acceptance.sh <command> --prefix <abs dir named rustright-acc-*> [options]
  install    --broker-bin P --client-bin P --broker-sha256 H --client-sha256 H --source-revision SHA40 --config FILE
  start      [--toolchain-path DIR]... [--env RUSTUP_HOME=..|CARGO_HOME=..|RUSTUP_TOOLCHAIN=..]... [--timeout-s N]
  readback   [--gate-entry FILE]
  run        [--pass NAME]... [--path-append DIR]... -- COMMAND [ARGS...]
  stop       [--timeout-s N] [--force-kill]
  status
  uninstall  [--archive-evidence NEWDIR]
See tools/install/linux-acceptance.md. Container-only; not a production installer.
EOF
  exit 2
}

[ $# -ge 1 ] || usage
COMMAND="$1"; shift
case "$COMMAND" in -h|--help|help) usage ;; esac
if [ "${1:-}" = "--prefix" ]; then
  PREFIX="${2:-}"; shift 2 || usage
else
  die "--prefix must be the first option after the command"
fi

case "$COMMAND" in
  install) cmd_install "$@" ;;
  start) cmd_start "$@" ;;
  readback) cmd_readback "$@" ;;
  run) cmd_run "$@" ;;
  stop) cmd_stop "$@" ;;
  status) cmd_status "$@" ;;
  uninstall) cmd_uninstall "$@" ;;
  *) usage ;;
esac
