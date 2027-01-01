package discover

import "testing"

func TestMemberCargoInputs(t *testing.T) {
	for _, section := range []string{"dependencies", "build-dependencies", "dev-dependencies", "target.'cfg(windows)'.dependencies"} {
		t.Run(section, func(t *testing.T) {
			doc, _, _ := run(t, kv(
				".gate.toml", "parallel_tests=true\n",
				"Cargo.toml", "[workspace]\nresolver='3'\nmembers=['app','bridge','used','unused','patched']\n[workspace.dependencies]\nrenamed={package='used',path='used'}\nother={path='unused'}\nalso={path='patched'}\n[patch.crates-io]\npatched={path='patched'}\n",
				"Cargo.lock", "\n",
				"app/Cargo.toml", named("app")+"[dependencies]\nbridge={path='../bridge'}\n[[bin]]\nname='app'\npath='../shared/main.rs'\n",
				"shared/main.rs", "const ROOT: &str = include_str!(\"../Cargo.toml\");\nconst S: &str = include_str!(\"../assets/data\");\n",
				"assets/data", "shared input",
				"bridge/Cargo.toml", named("bridge")+"["+section+"]\nrenamed.workspace=true\n",
				"used/Cargo.toml", named("used"), "unused/Cargo.toml", named("unused"), "patched/Cargo.toml", named("patched")))
			reads := strs(workspace(t, doc, "app")["reads"])
			wantIn(t, "reads", reads, "app", "bridge", "used", "patched", "Cargo.toml", "Cargo.lock", "shared", "assets/data")
			wantOut(t, "reads", reads, "unused")
		})
	}
}
