"""Translate the declared native roots into a real gate.json and native test steps."""
import json
from pathlib import Path
import subprocess
import sys
import tomllib


def prepare(repo):
    spec = tomllib.loads((repo / "fixture-declaration.toml").read_text(encoding="utf-8"))
    workspaces = []
    for declaration, test in zip(spec["products"], spec["tests"], strict=True):
        adapter = declaration["adapter"]
        root = declaration["root"]
        if not (test["root"] == root and test["adapter"] == adapter
                and declaration["required_outcomes"] == [test["id"]]
                and test["prerequisites"] == [declaration["id"]]
                and test["required"] and not test["expected_outputs"]):
            raise ValueError("Disconnected fixture declaration")
        product, = declaration["expected_outputs"]
        if product != "out/" + adapter + "/product":
            raise ValueError("Unexpected product")
        ws = dict(id=adapter, kind=adapter, dir=root, reads=[root])
        if adapter == "go":
            ws.update(toolchain=subprocess.check_output(["go", "env", "GOVERSION"], text=True).strip(),
                      build=[dict(cmd="go build .", outputs=["product{exe}"])],
                      tests=["go test -count=1 -v ."])
        elif adapter == "cargo":
            with (repo / root / "Cargo.toml").open("a", encoding="utf-8") as stream:
                stream.write('\n[profile.release]\nstrip = "symbols"\n')
            with (repo / root / "src/main.rs").open("a", encoding="utf-8") as stream:
                stream.write('\n#[test]\nfn check_embedding() {\n'
                             '    assert_eq!(include_str!("../../assets/embedded.txt").trim(), "embedded-v1");\n}\n')
            (repo / "rust-toolchain.toml").write_text(
                '[toolchain]\nchannel = "1.100.1"\ncomponents = ["rustfmt", "clippy"]\n', encoding="utf-8")
            (repo / root / "stage.cjs").write_text(
                """const fs=require("node:fs"),path=require("node:path");
const ext=process.platform==="win32"?".exe":"";
const dir=process.env.GATE_TARGET_DIR;
fs.copyFileSync(path.join(process.env.CARGO_TARGET_DIR,"release","gate-fixture-rust"+ext),
                path.join(dir,"product"+ext));
""", encoding="utf-8")
            ws["reads"] += ["assets/embedded.txt", "rust-toolchain.toml"]
            ws.update(b=["cargo clippy --locked --release --workspace --all-targets -- -D warnings",
                         "cargo test --release --locked --workspace --bins --tests --no-run"],
                      build=[dict(cmd="cargo build --locked --release && node stage.cjs",
                                  outputs=["product{exe}"])],
                      tests=["cargo test --release --locked --workspace --bins --tests --no-fail-fast"])
        elif adapter == "node":
            (repo / root / "stage.cjs").write_text(
                """const fs=require("node:fs");
process.chdir(process.env.GATE_TARGET_DIR);
require("./build.cjs");
fs.copyFileSync("out/web.txt","product");
""", encoding="utf-8")
            (repo / root / "verify.cjs").write_text(
                """const fs=require("node:fs");
process.chdir(process.env.GATE_TARGET_DIR);
require("node:test").test("web product",()=>{
  require("./test.cjs");
  require("node:assert/strict").deepStrictEqual(fs.readFileSync("product"),fs.readFileSync("out/web.txt"));
});
""", encoding="utf-8")
            ws.update(build=[dict(cmd="node stage.cjs", outputs=["product"])],
                      tests=["node --test --test-isolation=none --test-reporter=tap verify.cjs"])
        else:
            raise ValueError("Unknown native root")
        workspaces.append(ws)
    config = dict(checks=[dict(id="standard", standard=True)], workspaces=workspaces)
    (repo / "gate.json").write_text(json.dumps(config, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(dict(ok=True, workspaces=workspaces)))


if __name__ == "__main__":
    prepare(Path(sys.argv[1]))
