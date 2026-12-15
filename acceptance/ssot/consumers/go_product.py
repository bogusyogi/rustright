"""Keep mandatory direct Go QA and an independently executable stored product."""
import json
import os
from pathlib import Path
import shutil

from capabilities import Product, require, sha
from consumer_support import Blocked


def extra_cases():
    return [dict(id="RK-GO-PRODUCT-" + suffix, title=title, action=title, expected=title,
                 group_id="B03", polarity=polarity, record_ids=["L159","L178","L201"],
                 setup="Generate and check a Go-only declaration with the real pinned RightKit CLI and no cargo on PATH.",
                 execution_kind="native-journey", platforms=["windows","macos","linux"],
                 oracle="Named JSON test result, exact argv, independently hashed stored file and fresh executable output.",
                 implementation=dict(status="implemented", file="consumers/go_product.py",
                                     function="journey_go_product", test_ids=["RK-GO-PRODUCT-"+suffix]))
            for suffix, polarity, title in [
                ("P", "positive", "Build a Go executable, store and run its exact bytes, and observe its separate named QA"),
                ("N", "negative", "Delete only the stored executable. Require refusal despite passing QA, then repair without changing source")]]


def journey_go_product(r):
    if not r.native or not shutil.which("go") or not shutil.which("node"):
        raise Blocked("Go and Node required for the Go-only product generator")
    p = Product(r, "executable")
    p.write("app/go.mod", "module example.invalid/ssot-go\n\ngo 1.21\n")
    p.write("app/main.go", """package main
import ("fmt";"os")
func greet(name string) string {return "product-" + name}
func main(){fmt.Println(greet(os.Args[1]))}
""")
    p.write("app/main_test.go", """package main
import "testing"
func TestGreeting(t *testing.T){if greet("QA")!="product-QA"{t.Fatal("wrong greeting")}}
""")
    version = p.call(["go","env","GOVERSION"]).stdout.strip()
    build = dict(cmd="go build .", outputs=["hello{exe}"])
    declaration = dict(id="go-app", kind="go", dir="app", reads=["app"], toolchain=version,
                       build=[build], tests=["go test -count=1 -v ."])
    plan, capabilities = p.generate(declaration)
    require(capabilities == {"go"} and plan["workspaces"] == [declaration], "Wrong generated Go-only plan")
    name = "hello.exe" if os.name == "nt" else "hello"

    def admitted():
        reply = p.build()
        test, = reply["go_qa"]
        log = Path(test["log"])
        events = [json.loads(line) for line in log.read_text().splitlines() if line.startswith("{")]
        require(test["status"] == "pass" and [e["Action"] for e in events
                if e.get("Test") == "TestGreeting" and e["Action"] != "output"] == ["run","pass"],
                "Named Go test did not execute successfully")
        job, = reply["results"]
        step, = job["steps"]
        argv = step["argv"]
        require(step["name"] == "build:1" and step["status"] == "pass" and
                argv[:-2] == ["go","build","-mod=readonly","-trimpath","-buildvcs=false","-o"]
                and argv[-1] == "." and Path(argv[-2]).name == name, "Unexpected executable producer or duplicated QA")
        row = p.stored()["go-app"]
        stored, = row["stored"]
        path = Path(stored["folder"]) / name
        require(not row["not_stored"] and stored["step"] == "build:1" and path.is_relative_to(p.home)
                and not path.is_symlink() and not path.samefile(argv[-2])
                and sha(path) == sha(Path(argv[-2])) == stored["sha256"][name] == step["sha256"][name],
                "Go product identity mismatch")
        challenge = os.urandom(12).hex()
        require(p.call([path, challenge]).stdout.strip() == "product-" + challenge,
                "The stored Go binary did not produce the expected response")
        return path, dict(commit=p.commit_id, plan=sha(p.config), product=sha(path), test="TestGreeting",
                          qa_log=sha(log), job=job["job"], challenge=challenge, output=argv[-2])

    binary, baseline = admitted()
    r.check("RK-GO-PRODUCT-P", True, baseline)
    before = sorted((path.relative_to(p.home).as_posix(), sha(path)) for path in (p.home/"logs/goqa").rglob("*.log"))
    binary.unlink()
    refused = json.loads(p.call([r.gate, "stored", p.repo, "--to", "compile"], (1,)).stdout)
    require(refused["class_a"] == "pass" and refused["commit"] == p.commit_id
            and refused["workspaces"]["go-app"] == {"not_stored":["build:1"],"stored":[]}
            and before and before == sorted((path.relative_to(p.home).as_posix(), sha(path))
                                            for path in (p.home/"logs/goqa").rglob("*.log"))
            and not binary.exists() and sha(Path(baseline["output"])) == baseline["product"],
            "Missing Go executable was admitted, QA changed, or admission silently repaired it")
    repaired, after = admitted()
    r.check("RK-GO-PRODUCT-N", repaired == binary and baseline["job"] != after["job"]
            and baseline["product"] == after["product"], dict(missing=refused["workspaces"], repaired=after))
