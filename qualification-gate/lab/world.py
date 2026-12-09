"""A random Rust repository for the lab, made from one seed.

Every world has the shapes the gate has met in real work, in small: two
workspaces that share a crate, a procedural macro, a build script that reads
a folder and a variable, sometimes a build script that watches the commit,
a doctest, a crate used only by another's tests, a feature, an example, an
integration test, a package made by a native tool, and a folder of documents
no step reads.

Each crate has a number. A program prints the sum of the numbers of
everything it is built from, so what a program prints says which sources it
was built from. That is how the lab tells a stale program from a fresh one.
"""
import json
import pathlib
import re
import sys

PY = sys.executable.replace("\\", "/")
PY = '"%s"' % PY if " " in PY else PY

OWN = re.compile(rb"(const OWN: u64 = )(\d+);")


class World:
    def __init__(self, rng, root):
        self.rng, self.root = rng, pathlib.Path(root)
        self.crates = {}  # name -> {"ws", "kind", "uses", "tests_use"}
        self.watches_commit = rng.random() < 0.4
        self.two = rng.random() < 0.7
        self._shape()

    # -- the shape ---------------------------------------------------------

    def _add(self, name, ws, kind, uses=(), tests_use=()):
        self.crates[name] = {"ws": ws, "kind": kind, "uses": list(uses), "tests_use": list(tests_use)}

    def _shape(self):
        rng = self.rng
        self._add("mac", "app", "macro")
        self._add("codegen", "app", "gen")
        special = ["mac", "codegen"]
        if self.watches_commit:
            self._add("stamp", "app", "stamp")
            special.append("stamp")
        self._add("helper", "app", "lib")  # used only by tuse's tests
        self._add("shell_ui", "app", "ui")  # embeds what the setup step generates
        layers = []
        for depth in (1, 2, 3):
            names = ["l%d_%s" % (depth, "abc"[i]) for i in range(rng.randint(2, 3) if depth < 3 else rng.randint(1, 2))]
            for name in names:
                below = special if depth == 1 else layers[-1]
                uses = rng.sample(below, rng.randint(1, min(2, len(below))))
                if depth == 2 and rng.random() < 0.3:
                    uses.append(rng.choice(special))
                self._add(name, "app", "lib", sorted(set(uses)))
            layers.append(names)
        self._add("doc_l", "app", "doc", [rng.choice(layers[0])])
        self._add("tuse", "app", "lib", [rng.choice(layers[1])], ["helper"])
        self._add("app", "app", "bin", sorted(set(layers[2] + ["doc_l", "shell_ui", rng.choice(layers[0])])))
        self.shared = rng.choice(layers[1])
        if self.two:
            self._add("t_lib", "tools", "lib", [self.shared, "mac"])
            self._add("t_bin", "tools", "bin", ["t_lib"])
        self.layers = layers
        # Two crates that come from a registry, not from the repository: the same
        # compiled unit wherever they are built, unless the features asked differ.
        self.vendored = {layers[0][0]: ['vend_a = "1"', 'vend_b = "1"']}
        if self.two:
            more = rng.random() < 0.3
            self.vendored["t_lib"] = ['vend_a = "1"', 'vend_b = { version = "1", features = ["more"] }' if more else 'vend_b = "1"']

    def members(self, ws):
        return [n for n, c in self.crates.items() if c["ws"] == ws]

    def folder(self, name):
        return "%s/crates/%s" % (self.crates[name]["ws"], name)

    def users(self, name):
        """name and every crate built from it, by any kind of dependency."""
        seen, todo = set(), [name]
        while todo:
            n = todo.pop()
            if n not in seen:
                seen.add(n)
                todo += [m for m, c in self.crates.items() if n in c["uses"] or n in c["tests_use"]]
        return seen

    # -- the files ---------------------------------------------------------

    def write(self):
        root, rng = self.root, self.rng
        put = lambda rel, text: (root / rel).parent.mkdir(parents=True, exist_ok=True) or (root / rel).write_text(text, newline="\n")
        put("docs/notes.md", "# Notes\n\nNo step reads this folder.\n")
        put(".gitignore", "target/\ndist/\n")
        put("app/web/src/one.txt", "screen %d\n" % rng.randint(0, 999))
        put("app/web/src/two.txt", "panel\n")
        put("app/web/bundle.py", BUNDLE)
        # The registry stands beside the repository, at one place for every copy of the commit, as
        # Cargo's own registry folder does. Cargo compiles a crate again when the path to its source differs.
        put(".cargo/config.toml", '[source.crates-io]\nreplace-with = "vendored"\n\n[source.vendored]\ndirectory = "%s"\n' % (root.parent / "registry").as_posix())
        for vend, extra in (("vend_a", ""), ("vend_b", '\n[features]\nmore = []\n')):
            put("../registry/%s-1.0.0/Cargo.toml" % vend, '[package]\nname = "%s"\nversion = "1.0.0"\nedition = "2021"\n%s' % (vend, extra))
            put("../registry/%s-1.0.0/.cargo-checksum.json" % vend, '{"files":{}}\n')
        put("../registry/vend_a-1.0.0/src/lib.rs", "pub fn weight() -> u64 {\n    %d\n}\n" % rng.randint(1, 9))
        put("../registry/vend_b-1.0.0/build.rs", VEND_BUILD)
        put("../registry/vend_b-1.0.0/src/lib.rs", 'include!(concat!(env!("OUT_DIR"), "/made.rs"));\n\npub fn weight() -> u64 {\n'
            '    if cfg!(feature = "more") {\n        MADE + 100\n    } else {\n        MADE\n    }\n}\n')
        for ws in ("app", "tools") if self.two else ("app",):
            put(ws + "/Cargo.toml", '[workspace]\nresolver = "2"\nmembers = ["crates/*"]\n\n[profile.release]\ndebug = false\n')
        for name, crate in self.crates.items():
            base, kind = self.folder(name), crate["kind"]
            own = rng.randint(2, 90)
            deps = "".join('%s = { path = "%s" }\n' % (d, self._path(name, d)) for d in crate["uses"])
            deps += "".join(line + "\n" for line in self.vendored.get(name, []))
            dev = "".join('%s = { path = "%s" }\n' % (d, self._path(name, d)) for d in crate["tests_use"])
            manifest = '[package]\nname = "%s"\nversion = "0.1.0"\nedition = "2021"\npublish = false\n' % name
            if kind == "macro":
                manifest += "\n[lib]\nproc-macro = true\n"
            if kind == "bin" and name == "app":
                manifest += '\n[features]\ndefault = []\nloud = []\n'
            if deps:
                manifest += "\n[dependencies]\n" + deps
            if dev:
                manifest += "\n[dev-dependencies]\n" + dev
            put(base + "/Cargo.toml", manifest)
            total = " + ".join(["OWN"] + [self._term(d) for d in crate["uses"]] + (["vend_a::weight()", "vend_b::weight()"] if name in self.vendored else []))
            if kind == "macro":
                put(base + "/src/lib.rs", "use proc_macro::TokenStream;\n\nconst OWN: u64 = %d;\n\n#[proc_macro]\npub fn seed(_input: TokenStream) -> TokenStream {\n"
                    '    format!("{OWN}u64").parse().unwrap()\n}\n' % own)
            elif kind == "gen":
                put(base + "/data/one.txt", "%d\n" % rng.randint(1, 50))
                put(base + "/data/two.txt", "%d\n" % rng.randint(1, 50))
                put(base + "/build.rs", GEN_BUILD)
                put(base + "/src/lib.rs", 'include!(concat!(env!("OUT_DIR"), "/gen.rs"));\n\npub fn weight() -> u64 {\n    GEN\n}\n')
            elif kind == "stamp":
                put(base + "/build.rs", 'fn main() {\n    println!("cargo:rerun-if-changed=../../../.git/HEAD");\n}\n')
                put(base + "/src/lib.rs", "pub const OWN: u64 = %d;\n\npub fn weight() -> u64 {\n    OWN\n}\n" % own)
            elif kind == "ui":
                put(base + "/src/lib.rs", "pub const OWN: u64 = %d;\n\npub fn weight() -> u64 {\n"
                    '    OWN + include_str!("../../../web/dist/bundle.txt").len() as u64\n}\n' % own)
            elif kind == "doc":
                put(base + "/src/lib.rs", "pub const OWN: u64 = %d;\n\n/// One more than `n`.\n///\n/// ```\n/// assert_eq!(doc_l::plus(1), 2);\n/// ```\n"
                    "pub fn plus(n: u64) -> u64 {\n    n + 1\n}\n\npub fn weight() -> u64 {\n    plus(%s)\n}\n" % (own, total))
            else:
                body = "pub const OWN: u64 = %d;\n\npub fn weight() -> u64 {\n    %s\n}\n" % (own, total)
                if name == "app":
                    body = ("pub const OWN: u64 = %d;\n\npub fn weight() -> u64 {\n    let base = %s;\n"
                            '    if cfg!(feature = "loud") {\n        base + 1000\n    } else {\n        base\n    }\n}\n' % (own, total))
                if crate["tests_use"] or rng.random() < 0.5:
                    extra = "".join(" + %s::weight()" % d for d in crate["tests_use"])
                    body += "\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn weighs() {\n        assert!(super::weight()%s > 0);\n    }\n}\n" % extra
                put(base + "/src/lib.rs", body)
            if kind == "bin":
                put(base + "/src/main.rs", 'fn main() {\n    println!("{}", %s::weight());\n}\n' % name)
            if name == "app":
                put(base + "/examples/show.rs", 'fn main() {\n    println!("show {}", app::weight());\n}\n')
                put(base + "/tests/it.rs", "#[test]\nfn runs() {\n    assert!(app::weight() > 0);\n}\n")
        put("app/pack.cmake", PACK)

    def _path(self, user, dep):
        if self.crates[user]["ws"] == self.crates[dep]["ws"]:
            return "../" + dep
        return "../../../%s" % self.folder(dep)

    def _term(self, dep):
        return "mac::seed!()" if self.crates[dep]["kind"] == "macro" else dep + "::weight()"

    # -- the step list -----------------------------------------------------

    def steps(self):
        flags = "--workspace --locked --offline --release"
        checks, spaces = [], []
        for ws in ("app", "tools") if self.two else ("app",):
            reads = ([ws] if ws == "app" else ["tools", "app/crates"]) + [".cargo"]
            checks.append({"id": ws + "-format", "cmd": "cargo fmt --all -- --check", "dir": ws, "reads": reads})
            checks.append({"id": ws + "-lock", "cmd": "cargo metadata --locked --offline --format-version 1 --no-deps", "dir": ws, "reads": reads})
            space = {"id": ws, "dir": ws, "reads": reads,
                     "b": ["cargo clippy %s --all-targets -- -D warnings" % flags, "cargo test %s --no-run" % flags, "cargo test %s --doc" % flags],
                     "build": ["cargo build %s" % flags, "cargo build %s --examples" % flags],
                     "tests": ["cargo test %s --no-fail-fast --lib --bins --tests" % flags]}
            if ws == "app":
                space["package"] = [{"cmd": "cmake -P pack.cmake", "outputs": ["package"]}]
                space["setup"] = [{"cmd": "%s web/bundle.py" % PY, "reads": ["app/web"], "outputs": ["web/dist"]}]
            spaces.append(space)
        return {"env": ["LAB_FLAVOUR"], "checks": checks, "workspaces": spaces}

    def dump(self):
        return json.dumps({"crates": self.crates, "shared": self.shared, "watches_commit": self.watches_commit}, indent=1, sort_keys=True)

    # -- edits -------------------------------------------------------------

    def bump(self, name):
        """Change a crate's number: an edit to its source."""
        kind = self.crates[name]["kind"]
        if kind == "ui" and self.rng.random() < 0.6:  # an edit to the frontend's source, not the crate's
            with open(self.root / "app" / "web" / "src" / "one.txt", "a", newline="\n") as f:
                f.write("more\n")
            return
        if kind == "gen":
            path = self.root / self.folder(name) / "data" / "one.txt"
            path.write_text("%d\n" % (int(path.read_text()) + 1), newline="\n")
            return
        path = self.root / self.folder(name) / "src" / "lib.rs"
        raw = path.read_bytes()
        assert OWN.search(raw), name
        path.write_bytes(OWN.sub(lambda m: m.group(1) + b"%d;" % (int(m.group(2)) + 1), raw, count=1))


VEND_BUILD = """use std::{env, fs, path::Path};

fn main() {
    println!("cargo:rerun-if-changed=build.rs");
    fs::write(Path::new(&env::var("OUT_DIR").unwrap()).join("made.rs"), "pub const MADE: u64 = 7;\\n").unwrap();
}
"""

GEN_BUILD = """use std::{env, fs, path::Path};

fn main() {
    println!("cargo:rerun-if-changed=data");
    println!("cargo:rerun-if-env-changed=LAB_FLAVOUR");
    let mut names: Vec<_> = fs::read_dir("data").unwrap().map(|e| e.unwrap().path()).collect();
    names.sort();
    let mut sum: u64 = 0;
    for path in names {
        sum += fs::read_to_string(&path).unwrap().trim().parse::<u64>().unwrap();
    }
    sum += env::var("LAB_FLAVOUR").map(|v| v.len() as u64).unwrap_or(0);
    let out = Path::new(&env::var("OUT_DIR").unwrap()).join("gen.rs");
    fs::write(out, format!("pub const GEN: u64 = {sum};\\n")).unwrap();
}
"""

PACK = """# The package: the app program and what it prints, made by a native tool.
set(target "$ENV{CARGO_TARGET_DIR}")
file(GLOB binary "${target}/release/app" "${target}/release/app.exe")
if(NOT binary)
  message(FATAL_ERROR "no app in ${target}/release")
endif()
file(REMOVE_RECURSE "${target}/package")
file(COPY ${binary} DESTINATION "${target}/package")
execute_process(COMMAND ${binary} OUTPUT_FILE "${target}/package/weight.txt" RESULT_VARIABLE failed)
if(failed)
  message(FATAL_ERROR "app failed: ${failed}")
endif()
"""

BUNDLE = """# The setup step: what a frontend build does, in small. It writes the bundle
# only when its content changes, as a careful build tool does.
import pathlib

text = "".join(p.read_text() for p in sorted(pathlib.Path("web/src").glob("*.txt")))
out = pathlib.Path("web/dist/bundle.txt")
out.parent.mkdir(parents=True, exist_ok=True)
if not out.exists() or out.read_text() != text:
    out.write_text(text)
"""
