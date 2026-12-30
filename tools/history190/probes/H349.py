from pathlib import Path

def fail(message):
    print("H349: " + message)
    raise SystemExit(1)

src = Path("qualification-gate/src/lints.go").read_text(encoding='utf-8')
if "features map[string]string" in src:
    fail("joint lint still stores and merges per-crate feature flags")
if "(?: --features ([\\w,-]+))?" in src:
    fail("joint lint regex still accepts feature leakage")
if 'l.names, l.reads[m[1]], jobs[i]["lint_with"]' not in src:
    fail("joint lint grouping does not preserve per-crate read sets without feature merge")
if 'key := digestOf([]any{ws.Dir, ws.Setup, r.cfg.workspaceContext(ws), m[2]})' not in src and 'key := digestOf([]any{ws.Dir, ws.Setup, r.cfg.workspaceContext(ws), m[2], jobs[i]["lint_scope"]})' not in src:
    fail("joint lint grouping key is not based on feature-free command flags")
if 'l.features.selection(names)' not in src and 'return "cargo clippy -p " + strings.Join(names, " -p ")' not in src:
    fail("joint lint command does not explicitly control feature selection")
