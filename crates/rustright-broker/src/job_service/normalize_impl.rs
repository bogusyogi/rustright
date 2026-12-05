//! Normalisation of a request into a `Job`. A child of `service` so it reaches `Inner`.

use super::*;

impl Inner {
    pub(super) fn normalize(&self, agent: &ManagedAgentRequest, raw: &Value, id: &str) -> RkResult<Job> {
        check_protocol(&agent.protocol)?;
        let mut gate_binding = self.prepare_reset_gate(agent)?;
        if agent.runtime != self.runtime {
            return Err(RkError::new("RustRight client/broker runtime digest mismatch"));
        }
        // GB-74: the field was stripped before the typed decode, so its type is judged here. Only a missing value or the string `class2` runs; a present
        // value of any other type (a number, null, an object) is invalid, never read as "absent".
        match raw.get("evidenceClass") {
            None => {}
            Some(Value::String(class)) if class == "class2" => {}
            Some(Value::String(class)) if class == "class1" => {
                return Err(coded("RK_CLASS1_UNAVAILABLE", "class-1 evidence is not ported in v1; refusing rather than downgrading to class2"));
            }
            Some(_) => return Err(coded("RK_EVIDENCE_CLASS_INVALID", "evidenceClass must be the string class1 or class2")),
        }
        let requested_argv = agent.request.argv.clone();
        // Attested requests (`docs/contracts/attested-runs.md`): refused up front unless they can be honoured.
        self.check_attestation_request(agent)?;
        let adapter = self.admit_adapter(agent)?;
        let frontend = serde_json::to_value(agent.request.frontend).ok().and_then(|v| v.as_str().map(str::to_owned)).ok_or_else(|| RkError::new("frontend is invalid"))?;
        let input = BuildRequestInput {
            frontend,
            argv: agent.request.argv.clone(),
            workspace: agent.request.workspace.clone(),
            environment: agent.request.environment.iter().map(|(k, v)| (k.clone(), v.clone())).collect(),
            profile: None,
            configuration: agent.request.configuration.clone().map(Value::Object),
            managed_tool_root: agent.request.managed_tool_root.clone(),
        };
        let mut request = normalize_managed_agent_request(input).map_err(policy_error)?;
        validate_managed_rustup_invocation(&agent.shim, &request.argv).map_err(policy_error)?;

        // A request carrying an execution block must be NESTED and name a parent.
        let execution = agent.execution.clone();
        let nested_requested = execution.as_ref().and_then(|e| e.mode.as_deref()) == Some("NESTED");
        let parent_id = if nested_requested { execution.as_ref().and_then(|e| e.parent_id.clone()) } else { None };
        // A nested cargo request with no live parent is refused with `RK_NESTED_WITHOUT_PARENT` before any
        // workspace is resolved or created (a nested build must never grow its own target root).
        if execution.is_some() && parent_id.is_none() {
            if agent.shim == "cargo" {
                return Err(coded(RK_NESTED_WITHOUT_PARENT, format!("{RK_NESTED_WITHOUT_PARENT}: a nested cargo request must name its parent job")));
            }
            return Err(RkError::new("nested execution requires parentId"));
        }
        let parent = match &parent_id {
            Some(parent_id) => match self.job(parent_id) {
                Some(parent) if lock(&parent).terminal.is_none() => Some(parent),
                _ if agent.shim == "cargo" => {
                    return Err(coded(RK_NESTED_WITHOUT_PARENT, format!("{RK_NESTED_WITHOUT_PARENT}: the parent job is unknown or already finished")));
                }
                _ => return Err(coded("RK_PARENT_NOT_ACTIVE", "nested parent request is not active")),
            },
            None => None,
        };
        if let Some(parent) = &parent {
            if let Some(ancestor) = self.snapshot_ancestor(parent)? {
                gate_binding = lock(&ancestor).gate_binding.clone();
                if let Some(binding) = &gate_binding {
                    binding.recheck_owner()?;
                }
            }
        }
        let parent_capability = parent.as_ref().map(|p| lock(p).capability.clone());
        let capability = match &adapter {
            Some((id, spec)) => adapter_capability(id, spec, &request.argv),
            None => self.policy.classify_nested(parent_capability.as_ref(), &agent.shim, &request.argv).map_err(policy_error)?,
        };
        if capability.compile && gate_binding.is_none() {
            return Err(coded("RK_CLASS_A_INVALID", "a compile requires the gate's commit & passing Class A verdict, or a verified admitted parent"));
        }
        // L21: a build request that names its own build directory is refused. The broker pins the managed
        // target; a caller `--target-dir`/`CARGO_TARGET_DIR` inside its own workspace is never honoured.
        if parent.is_none() && capability.compile {
            let workspace_path = Path::new(&agent.request.workspace);
            let named_dirs: Vec<String> = requested_argv
                .iter()
                .enumerate()
                .filter_map(|(i, arg)| if arg == "--target-dir" { requested_argv.get(i + 1).cloned() } else { arg.strip_prefix("--target-dir=").map(str::to_owned) })
                .chain(agent.request.environment.iter().filter(|(k, _)| k.eq_ignore_ascii_case("CARGO_TARGET_DIR")).map(|(_, v)| v.clone()))
                .collect();
            for named in named_dirs {
                let candidate = {
                    let path = Path::new(&named);
                    if path.is_absolute() {
                        path.to_path_buf()
                    } else {
                        workspace_path.join(path)
                    }
                };
                if candidate.starts_with(workspace_path) {
                    return Err(coded("RK_BUILD_DIR_REFUSED", format!("build request names its own build directory: {named}")));
                }
            }
        }
        validate_credential_stdin(capability.credential_stdin, agent.credential_stdin.as_deref())?;
        // Value-pinned `RUSTDOCFLAGS` (BROKER-CONTRACT): exactly `-D warnings`, on a root `cargo doc` or `cargo rustdoc`, whether the caller's environment (observed) or the
        // request names it. It is taken out of the environments judged below and reaches the job as `job.rustdoc_deny_warnings`; every other value, subcommand or
        // nested request keeps the refusal.
        let rustdoc_command = (parent.is_none() && agent.shim == "cargo" && adapter.is_none()).then_some(capability.command.as_deref()).flatten();
        let mut rustdoc_deny_warnings = false;
        let request_pairs: Vec<(String, String)> = request.environment.iter().map(|(k, v)| (k.clone(), v.clone())).collect();
        let (request_pairs, admitted_in_request) = rustright_policy::environment::take_rustdoc_deny_warnings(&request_pairs, rustdoc_command);
        if admitted_in_request {
            request.environment = request_pairs.into_iter().collect();
            rustdoc_deny_warnings = true;
        }
        let observed_pairs: Vec<(String, String)> = agent.observed_environment.iter().map(|(k, v)| (k.clone(), v.clone())).collect();
        rustdoc_deny_warnings |= rustright_policy::environment::take_rustdoc_deny_warnings(&observed_pairs, rustdoc_command).1;
        if request.environment.keys().any(|key| key.eq_ignore_ascii_case("RUSTDOCFLAGS")) {
            return Err(coded(rustright_policy::error::RK_REDIRECT_REFUSED, "managed agent request cannot set redirecting environment"));
        }
        let nested_compiler = parent.is_some() && matches!(agent.shim.as_str(), "rustc" | "rustdoc");
        let delegated_compiler = nested_compiler && parent_capability.as_ref().is_some_and(|p| p.lane == rustright_policy::Lane::Build && p.compile);
        let delegated_workspace_write =
            parent_capability.as_ref().is_some_and(|p| p.external && p.lane == rustright_policy::Lane::WorkspaceWrite) && capability.lane == rustright_policy::Lane::WorkspaceWrite;
        // A compiling `cargo` call made from inside a running Build job (a test building a throwaway crate)
        // runs in its parent's admission, with a target directory under the parent's workspace target.
        let delegated_cargo = parent.is_some() && agent.shim == "cargo" && capability.compile && parent_capability.as_ref().is_some_and(|p| p.lane == rustright_policy::Lane::Build && p.compile);
        // The same condition for a compile adapter (rightkit#1241): a JS build step run from inside a running compiling Build job rides that
        // job's admission, claim and checkout, exactly as `delegated_cargo` does; it takes no second admission, ticket or claim.
        let delegated_adapter = parent.is_some() && adapter.is_some() && capability.compile && parent_capability.as_ref().is_some_and(|p| p.lane == rustright_policy::Lane::Build && p.compile);
        let nested_target = match (&parent, delegated_cargo) {
            (Some(parent), true) => {
                // Roots carry their target as `--target-dir` in argv; cargo-ndk roots carry it in the environment.
                let (parent_target, adapter_parent) = {
                    let parent = lock(parent);
                    // An adapter's argv is not Cargo's: a `--target-dir` flag registered for it is never the parent's target.
                    let argv: &[String] = if parent.adapter.is_some() { &[] } else { &parent.invoke_argv };
                    let target = argv
                        .iter()
                        .position(|a| a == "--target-dir")
                        .and_then(|i| argv.get(i + 1).cloned())
                        .or_else(|| argv.iter().find_map(|a| a.strip_prefix("--target-dir=").map(str::to_owned)))
                        .or_else(|| parent.execution_environment.get("CARGO_TARGET_DIR").cloned())
                        .filter(|t| !t.is_empty());
                    (target, parent.adapter.is_some())
                };
                let Some(parent_target) = parent_target else {
                    return Err(coded(RK_NESTED_WITHOUT_PARENT, format!("{RK_NESTED_WITHOUT_PARENT}: the parent job has no workspace target yet")));
                };
                let name: String = Path::new(&request.workspace)
                    .file_name()
                    .map(|n| n.to_string_lossy().chars().map(|c| if c.is_ascii_alphanumeric() || c == '-' || c == '_' { c } else { '_' }).collect())
                    .filter(|n: &String| !n.is_empty())
                    .unwrap_or_else(|| "crate".to_owned());
                // Windows: `n`, not `nested`. cl.exe and nmake are not long-path aware, and HR's vendored openssl-sys under
                // `...\g\024\t\nested\src-tauri\x86_64-pc-windows-msvc\debug\build\...` reached 261 characters (MAX_PATH 260, C1083).
                let nested_dir = if cfg!(windows) { "n" } else { "nested" };
                // A compile adapter runs no Cargo of its own, so the cargo it starts (`tauri build`) is the build and uses the root's target
                // itself: the adapter then finds the binary where it set CARGO_TARGET_DIR. The subdirectory keeps a throwaway crate built under a
                // parent Cargo out of the target that Cargo holds locked.
                if adapter_parent {
                    Some(parent_target)
                } else {
                    Some(Path::new(&parent_target).join(nested_dir).join(name).to_string_lossy().into_owned())
                }
            }
            _ => None,
        };
        // GB-66: a root cargo compile signs the toolchain identity, so one that cannot be built is refused before anything is spawned.
        if parent.is_none() && agent.shim == "cargo" && capability.compile {
            if let Err(reason) = self.checked_toolchain_identity() {
                return Err(coded(rustright_policy::error::RK_TOOLCHAIN_IDENTITY_UNAVAILABLE, format!("{}: {reason}", rustright_policy::error::RK_TOOLCHAIN_IDENTITY_UNAVAILABLE)));
            }
        }
        if parent.is_some()
            && !matches!(capability.lane, rustright_policy::Lane::Control | rustright_policy::Lane::Analysis)
            && !delegated_workspace_write
            && !delegated_compiler
            && !delegated_cargo
            && !delegated_adapter
        {
            return Err(coded("RK_NESTED_HEAVY_REJECTED", "nested non-control work is rejected"));
        }
        if let (Some(parent), Some(execution)) = (&parent, &execution) {
            // Constant-time comparison of the parent's per-root capability token.
            let supplied = execution.capability_token.clone().unwrap_or_default();
            let expected = lock(parent).root_token.clone();
            if !constant_time_eq(supplied.as_bytes(), expected.as_bytes()) {
                return Err(coded("RK_PARENT_CAPABILITY_INVALID", "nested capability token is invalid"));
            }
        }
        // Host build rules (rightkit#97), for root Cargo jobs and root compiler compiles: delegated compiler calls run inside their root.
        // Astra review 2026-10-26: a root rustc/rustdoc compile (no parent job) takes the same build rules and check admission as a root cargo one.
        let compiler_root = parent.is_none() && matches!(agent.shim.as_str(), "rustc" | "rustdoc") && capability.compile;
        // A root compile adapter takes the whole of root cargo admission except what reads Cargo's argv (`check_build_rules`, `adapter_root`).
        let adapter_root = parent.is_none() && adapter.is_some() && capability.compile;
        let (build_repository, observed_only) = if parent.is_none() && (agent.shim == "cargo" || compiler_root || adapter_root) {
            self.check_build_rules(
                agent,
                gate_binding.as_ref().map_or(request.workspace.as_str(), |binding| binding.primary.to_str().unwrap_or(&request.workspace)),
                &request.argv,
                capability.compile,
                compiler_root,
                adapter_root,
                gate_binding.as_ref(),
            )?
        } else {
            (None, false)
        };

        super::journal_impl::AdmissionCore::resolve_repository(self, id, build_repository.clone());

        let cargo_tool_id = self.config.shims.get("cargo").cloned().unwrap_or_else(|| "cargo".into());
        let cargo_path = lock(&self.tools).verify(&cargo_tool_id).map_err(|error| self.tool_registry_error(id, error))?.tool.path;
        // Workspace discovery runs with the process environment plus the managed `CARGO_HOME`.
        let workspace_env: BTreeMap<String, String> = {
            let mut env: BTreeMap<String, String> = std::env::vars().collect();
            env.insert("CARGO_HOME".to_owned(), self.state.paths().base.join("global").join("cargo-home").to_string_lossy().into_owned());
            env
        };
        let (execution_cwd, workspace_root) = match &parent {
            Some(parent) => self.nested_roots(parent, &capability, delegated_compiler, delegated_cargo, &request.workspace)?,
            None if gate_binding.is_some() => {
                let binding = gate_binding.as_ref().expect("checked");
                let cwd = std::fs::canonicalize(&agent.request.workspace).map_err(|e| coded("RK_SNAPSHOT_CWD", e.to_string()))?;
                if !cwd.starts_with(&binding.snapshot) {
                    return Err(coded("RK_SNAPSHOT_CWD", "cwd escaped snapshot"));
                }
                if agent.shim == "cargo" || adapter_root {
                    rustright_policy::cargo_config::reject_workspace_cargo_configuration(&cwd.to_string_lossy(), rustright_policy::cargo_config::DEFAULT_MAX_BYTES).map_err(policy_error)?;
                }
                // Keep existing app target identity, execute only snapshot bytes.
                (cwd.to_string_lossy().into_owned(), Some(binding.primary.to_string_lossy().into_owned()))
            }
            None if capability.workspace_access == rustright_policy::WorkspaceAccess::None => (request.workspace.clone(), None),
            None => {
                if agent.shim == "cargo" || adapter_root {
                    rustright_policy::cargo_config::reject_workspace_cargo_configuration(&request.workspace, rustright_policy::cargo_config::DEFAULT_MAX_BYTES).map_err(policy_error)?;
                }
                let resolved = self.resolver.resolve(Path::new(&request.workspace), &cargo_path, &workspace_env)?;
                (resolved.execution_cwd, Some(resolved.workspace_root))
            }
        };
        // A child of a snapshot-bound parent inherits its containment (rustright#190 D8): containment only, no lease, no ledger slot, no evidence and no tree bind
        // (the parent's own START and exit binds cover what its children write). The child runs where it is told, nothing is moved for it, so `live` is the snapshot
        // itself: its working directory and path options are judged exactly as they will run, and a path naming the live checkout is outside.
        // A child whose working directory `nested_roots` placed outside the snapshot (a rustc compiling a registry dependency in `CARGO_HOME`, a throwaway
        // crate in the temp dir or target) keeps today's confinement; only the live checkout is refused to it, as a working directory or, for cargo, as any
        // absolute argument.
        if let Some(parent) = &parent {
            // Taken from the nearest bound ancestor, not the named parent alone: a grandchild naming an intermediate (unbound) job is contained the same way.
            let bound = match self.snapshot_ancestor(parent)? {
                Some(ancestor) => {
                    let live = lock(&ancestor);
                    live.gate_binding.as_ref().map(|binding| (binding.snapshot.clone(), binding.output_dir.clone(), binding.primary.clone()))
                }
                None => None,
            };
            if let Some((snapshot, output_dir, primary)) = bound {
                let cwd = Path::new(&execution_cwd);
                let canonical = |path: &Path| std::fs::canonicalize(path).unwrap_or_else(|_| path.to_path_buf());
                let (snapshot_root, live) = (canonical(&snapshot), canonical(&primary));
                let in_snapshot = canonical(cwd).starts_with(&snapshot_root);
                let in_live = |path: &Path| {
                    let path = canonical(path);
                    path.starts_with(&live) && !path.starts_with(&snapshot_root)
                };
                let judged = if capability.workspace_access == rustright_policy::WorkspaceAccess::None && agent.shim != "cargo" {
                    Ok(())
                } else if in_live(cwd) {
                    Err(format!("the working directory {} is inside the live checkout {}, not the snapshot {}", cwd.display(), live.display(), snapshot_root.display()))
                } else if agent.shim == "cargo" {
                    if let Some(reason) = rustright_policy::command_policy::carried_refusal(&request.argv) {
                        return Err(coded("RK_CHECK_ERROR", format!("snapshot admission: {reason}")));
                    }
                    if in_snapshot {
                        super::super::snapshot_paths::contain_paths(&snapshot, &snapshot, output_dir.as_deref(), cwd, &request.argv)
                    } else {
                        let named =
                            request.argv.iter().map(|arg| arg.split_once('=').map_or(arg.as_str(), |(_, value)| value)).find(|value| Path::new(value).is_absolute() && in_live(Path::new(value)));
                        named.map_or(Ok(()), |value| Err(format!("{value} names the live checkout {}, not the snapshot", live.display())))
                    }
                } else if in_snapshot {
                    // rustc, rustdoc and an adapter take their own arguments (`-C opt-level=3`): never read through cargo's option parser, the working directory alone.
                    super::super::snapshot_paths::contain_paths(&snapshot, &snapshot, output_dir.as_deref(), cwd, &[])
                } else {
                    Ok(())
                };
                judged.map_err(|e| coded(super::gate_admission::RK_PATH_ERROR, format!("RK_CHECK_ERROR: snapshot paths: {e}")))?;
            }
        }
        // The directory the job will run in is final here: a script runner's script is judged against it, not only against the request's own path.
        // (GB-16: a snapshot-bound call for a removed directory runs in the snapshot's counterpart, where START judges these against what exists.)
        if let Some((_, spec)) = adapter.as_ref() {
            rustright_policy::adapter::check_script_positional(spec, &request.argv, Path::new(&execution_cwd)).map_err(|m| coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, m))?;
            if spec.compile || spec.snapshot {
                rustright_policy::adapter::check_workspace_paths(spec, &request.argv, Path::new(&execution_cwd)).map_err(|m| coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, m))?;
            }
            if spec.tool == "swift" {
                rustright_policy::adapter::check_swift_package(&request.argv, Path::new(&execution_cwd)).map_err(|m| coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, m))?;
            }
        }
        // The repository root is the parent's, else the resolved workspace root, else none.
        let parent_repository = parent.as_ref().and_then(|p| lock(p).repository_root.clone());
        let repository_root = match (parent_repository, &workspace_root) {
            (Some(root), _) => Some(root),
            (None, Some(root)) => Some(resolve_repository_root(Path::new(root))?),
            (None, None) => None,
        };
        // `cargo ndk` (Orthic-Labs/rustright#8) names its targets with `-t`, as ABIs, and Cargo gets them from
        // cargo-ndk: the root pins no single Rust target and the broker adds no `--target` to its argv. A root
        // `cargo ndk` is judged here, before it queues: its output directory must stay inside the workspace, and
        // the NDK variables it is sent must pass the request-environment rule.
        let ndk_root_job = parent.is_none() && capability.external && capability.command.as_deref() == Some("ndk");
        if ndk_root_job {
            let invocation = rustright_policy::ndk::parse_ndk_argv(&request.argv).map_err(policy_error)?;
            if let Some(output) = &invocation.output_dir {
                let root = workspace_root.as_deref().unwrap_or(&execution_cwd);
                rustright_policy::ndk::check_output_dir(output, &execution_cwd, root).map_err(policy_error)?;
            }
            let pairs: Vec<(String, String)> = request.environment.iter().map(|(key, value)| (key.clone(), value.clone())).collect();
            rustright_policy::normalize_request_environment(&pairs).map_err(policy_error)?;
        }
        let targets = self.resolve_targets(agent, &request.argv, adapter.is_none(), ndk_root_job)?;
        let tool_id = capability.external_tool_id.clone().or_else(|| self.config.shims.get(&agent.shim).cloned()).ok_or_else(|| RkError::new(format!("no registered tool for shim {}", agent.shim)))?;
        let tool = lock(&self.tools).verify(&tool_id).map_err(|error| self.tool_registry_error(id, error))?;
        if let Some(digest) = &capability.external_digest {
            if tool.tool.sha256 != *digest {
                return Err(coded("TOOL_CHANGED", "registered external tool digest changed"));
            }
        }
        let priority_workspace = gate_binding.as_ref().map(|binding| binding.primary.to_string_lossy().into_owned()).unwrap_or_else(|| request.workspace.clone());
        let (priority, origin, tier) = self.queue_priority(agent, &priority_workspace, parent.is_none());
        // Identical-request coalescing applies to root requests only.
        // An attested request is bound to its own nonce and is never merged into another caller's job.
        // Declared test variables (`.rustright/broker.json (forwardEnv)`): only with a root runtime Cargo command, and only
        // names the declaration this broker reads from the resolved workspace lists.
        let mut forwarded_env: Vec<String> = Vec::new();
        let test_environment = if agent.test_environment.is_empty() {
            BTreeMap::new()
        } else {
            use rustright_policy::test_env::{forbidden_declared_forward_name, is_runtime_command, repository_forward_env, RK_TEST_ENV_INVALID, RK_TEST_ENV_UNDECLARED};
            if parent.is_some() || agent.shim != "cargo" || !is_runtime_command(&request.argv) {
                return Err(coded(RK_TEST_ENV_UNDECLARED, "a test environment is accepted only with a root cargo test, bench, run or nextest"));
            }
            let start = workspace_root.clone().unwrap_or_else(|| execution_cwd.clone());
            // The repository's own declaration: `forwardEnv` in `.rustright/broker.json` (read by the policy crate).
            let declared: Vec<String> = repository_forward_env(repository_root.as_deref().map(Path::new).unwrap_or(Path::new(&start))).map_err(|message| coded(RK_TEST_ENV_INVALID, message))?;
            if let Some(refused) = declared.iter().find_map(|name| forbidden_declared_forward_name(name)) {
                return Err(coded(RK_TEST_ENV_INVALID, refused));
            }
            // The host's `buildRules.forwardTestEnv` (this repository's `owner/name`, or `*`) also admits names,
            // for `cargo test` only; the receipt records those names.
            let origin = rustright_policy::build_rules::repository_of(Path::new(&priority_workspace)).and_then(|r| r.origin);
            let host_allows = |name: &str| {
                self.config
                    .build_rules
                    .forward_test_env
                    .iter()
                    .any(|(repo, names)| (repo == "*" || origin.as_deref().is_some_and(|origin| repo.eq_ignore_ascii_case(origin))) && names.iter().any(|n| n == name))
            };
            let is_test = request.argv.iter().find(|arg| !arg.starts_with('+')).is_some_and(|arg| matches!(arg.as_str(), "test" | "t"));
            for name in agent.test_environment.keys().filter(|name| !declared.contains(name)) {
                if !host_allows(name) {
                    return Err(coded(
                        RK_TEST_ENV_UNDECLARED,
                        format!("{name} is not declared in this repository's .rustright/broker.json (forwardEnv) nor listed in the host's buildRules.forwardTestEnv for it"),
                    ));
                }
                if !is_test {
                    return Err(coded(RK_TEST_ENV_UNDECLARED, format!("{name} is listed in buildRules.forwardTestEnv, which forwards to cargo test only")));
                }
                forwarded_env.push(name.clone());
            }
            agent.test_environment.clone()
        };
        // The bytes a request compiles must be part of its key. A snapshot request names them (its commit tree); a request with no carrier
        // on a host with a trusted entry is refused at admission, so none merges.
        let bytes_known_at_admission = gate_binding.is_some() || !capability.compile;
        let coalescing_key = (parent.is_none()
            && agent.attestation.is_none()
            && capability.compile
            && capability.artifact_write
            && !capability.resident_after_build
            && agent.shim == "cargo"
            && workspace_root.is_some()
            && bytes_known_at_admission)
            // The environment is part of the request: two builds that differ only in it must not merge. Nor may a root
            // naming a quiet lease merge into one that names another (or none): the lease holder's request must get its
            // own scheduler ticket, or it would wait behind the gate as the other's client and its receipt carry no lease.
            // And the tree and checker the request was admitted on: a request for other bytes never joins a job admitted for these.
            .then(|| {
                serde_json::to_string(&json!([
                    workspace_root,
                    execution_cwd,
                    agent.shim,
                    tool_id,
                    request.argv,
                    self.config.defaults.toolchain,
                    request.environment,
                    rustdoc_deny_warnings,
                    test_env_digests(&test_environment),
                    agent.quiet_lease,
                    parent.is_none() && agent.require_warm,
                    gate_binding.as_ref().map(|binding| binding.tree.clone())
                ]))
                .unwrap_or_default()
            });
        // A delegated compiler never writes artifacts and skips root services.
        let effective = if nested_compiler { rustright_policy::CommandClassification { artifact_write: false, nested_override: true, ..capability.clone() } } else { capability.clone() };
        // Delegated compiler requests carry only the delegated environment subset.
        let request_environment = if nested_compiler {
            let pairs: Vec<(String, String)> = request.environment.iter().map(|(k, v)| (k.clone(), v.clone())).collect();
            rustright_policy::normalize_delegated_compiler_environment(&pairs).map_err(policy_error)?
        } else {
            request.environment.clone()
        };
        // BR5 and BR19 `environment.dropped`: the names the delegated-environment subset removed, and the caller variables the client did not forward
        // (names only: evidence, not part of the request identity).
        let mut dropped_env: Vec<String> = request.environment.keys().filter(|key| !request_environment.keys().any(|kept| kept.eq_ignore_ascii_case(key))).cloned().collect();
        dropped_env.extend(agent.dropped_environment.iter().cloned());
        dropped_env.sort();
        dropped_env.dedup();
        // A nested non-compiler's observed environment must match the parent's controlled environment.
        let observed: BTreeMap<String, String> = if nested_compiler { BTreeMap::new() } else { agent.observed_environment.clone().into_iter().collect() };
        // The admitted `RUSTDOCFLAGS` is not a conflict with the managed environment: it is the one value the job adds to it (`rustdoc_deny_warnings`, set at run).
        let judged: Vec<(String, String)> = observed.iter().map(|(k, v)| (k.clone(), v.clone())).collect();
        let (judged, _) = rustright_policy::environment::take_rustdoc_deny_warnings(&judged, rustdoc_command);
        let mut discovery_ms: u64 = 0;
        if !nested_compiler {
            // Every non-nested-compiler request is validated against the environment the job will really run
            // with: the parent's for a nested request, the managed one for a root. A root carrying an ambient
            // RUSTFLAGS or CARGO_TARGET_DIR is refused with the typed "conflicting X" error, never silently
            // given the override dropped.
            let expected: Vec<(String, String)> = match &parent {
                Some(parent) => lock(parent).execution_environment.iter().map(|(k, v)| (k.clone(), v.clone())).collect(),
                // An observation from a non-primary checkout holds no workspace state (#138): the environment it is judged
                // against is the managed one without a target directory, as it will run.
                None if observed_only => self.managed_environment(None, id, "").into_iter().collect(),
                None => match &workspace_root {
                    Some(root) => {
                        // Not recovered here (GB-78): normalisation runs before the job is queued, and a recovery can take long. The queued job waits for it
                        // ([`Self::wait_for_recovery`]) before it is admitted. Recovery never moves a workspace to a new generation, so the layout
                        // this validation reads is the one the recovered workspace has.
                        let workspace = self.state.workspace(Path::new(root))?;
                        discovery_ms = workspace.discovery_ms;
                        self.managed_environment(Some(&workspace), id, "").into_iter().collect()
                    }
                    None => workspace_env.iter().filter(|(key, _)| key.as_str() == "CARGO_HOME").map(|(k, v)| (k.clone(), v.clone())).collect(),
                },
            };
            rustright_policy::validate_managed_rust_environment(&judged, &expected).map_err(policy_error)?;
        }
        let root_token = match &parent {
            Some(parent) => lock(parent).root_token.clone(),
            None => new_root_token(),
        };
        let mut job = Job::new(
            id.to_owned(),
            agent.shim.clone(),
            request.argv.clone(),
            execution_cwd,
            effective,
            self.now(),
            self.config.bounds.output_buffer_bytes.map(|v| v as usize).unwrap_or(DEFAULT_OUTPUT_BYTES),
        );
        job.root_token = root_token;
        // Held in memory only: never persisted, logged, listed, or placed in argv.
        job.credential = agent.credential_stdin.clone();
        job.parent_id = parent_id.clone();
        job.nested_target = nested_target;
        job.workspace_root = workspace_root;
        job.repository_root = repository_root;
        job.priority = priority;
        job.tier = tier;
        job.lane = capability.lane.as_str();
        // The primary target is the host's own when the job names it (the prebuilt OpenSSL, the cache cohort and the census key on it),
        // else the first named.
        let native = self.config.defaults.target_triple.as_deref();
        job.target_triple = targets.iter().find(|triple| Some(triple.as_str()) == native).or_else(|| targets.first()).cloned();
        job.target_triples = targets;
        job.coalescing_key = coalescing_key;
        // Root requests only: a nested compiler call runs inside its parent's admission.
        job.exclusive = if parent.is_none() { agent.exclusive.clone() } else { Vec::new() };
        // Root requests only: the lease holds roots at the scheduler; a nested call rides its root's permit.
        job.quiet_lease = if parent.is_none() { agent.quiet_lease.clone() } else { None };
        job.require_warm = parent.is_none() && agent.require_warm;
        // One build per Cargo workspace (interface item 20): builds of one workspace share its one target, so they wait for each other in arrival
        // order; different workspaces of one repository build in parallel within the budget.
        if let (None, Some(repository)) = (&parent, &build_repository) {
            // B1 (Class A/B inefficiencies): a swift build writes only its own package's SwiftPM scratch (GB-67), never the repository's Cargo target, so it
            // queues per package instead of behind every cargo job of the repository (HR 9c1b15fa: three swift builds waited 47-85 s). The other-checkout
            // refusal still judges it by `build_repository`.
            let swift_package = adapter
                .as_ref()
                .filter(|(_, spec)| gate_binding.is_none() && spec.tool == "swift")
                .map(|_| {
                    let argv = &request.argv;
                    argv.iter()
                        .position(|arg| arg == "--package-path")
                        .and_then(|at| argv.get(at + 1).cloned())
                        .or_else(|| argv.iter().find_map(|arg| arg.strip_prefix("--package-path=").map(str::to_owned)))
                        .unwrap_or_else(|| ".".to_owned())
                })
                .map(|package| Path::new(&job.execution_cwd).join(package).to_string_lossy().into_owned());
            let workspace = job.workspace_root.clone().unwrap_or_else(|| repository.clone());
            job.exclusive.push(match swift_package {
                Some(package) => format!("repository:{repository}#swift:{package}"),
                None => format!("workspace:{repository}#{workspace}"),
            });
        }
        job.request_environment = request_environment;
        job.rustdoc_deny_warnings = rustdoc_deny_warnings;
        if rustdoc_deny_warnings {
            job.transformations.push(json!({
                "kind": "rustdoc-deny-warnings",
                "reason": "RUSTDOCFLAGS is admitted on a root `cargo doc` / `cargo rustdoc` only as exactly `-D warnings`; the broker sets it for the job",
                "environment": { "RUSTDOCFLAGS": rustright_policy::environment::RUSTDOC_DENY_WARNINGS },
            }));
        }
        job.dropped_env = dropped_env;
        job.test_environment = test_environment;
        job.forwarded_env = forwarded_env;
        if gate_binding.is_some() {
            job.gate_binding = gate_binding;
            job.coalescing_key = None;
            job.submitted_workspace = Some(agent.request.workspace.clone());
        }
        job.discovery_ms = discovery_ms;
        job.build_repository = build_repository;
        // Optional caller run identity is diagnostic only; it never cancels another request.
        job.run = if parent.is_none() { agent.run.clone() } else { None };
        job.state_free = observed_only;
        job.origin = if parent.is_none() { origin } else { None };
        job.observed_environment = observed;
        job.requested_argv = requested_argv.clone();
        if let Some(record) = transformation("request-normalisation", "the broker's request normalisation rewrote the arguments before classification", &requested_argv, &request.argv) {
            job.transformations.push(record);
        }
        job.adapter = adapter.clone();
        if let Some(attestation) = &agent.attestation {
            let core = rustright_protocol::attestation::request_core(
                &agent.shim,
                agent.adapter.as_deref(),
                &requested_argv,
                &agent.request.workspace,
                &agent.request.environment,
                &agent.observed_environment,
                attestation,
            );

            job.request_digest = Some(rustright_protocol::attestation::request_digest(&core));
            job.submitted_workspace = Some(agent.request.workspace.clone());
            if let Some(manifest) = &attestation.input_manifest {
                let entries: Vec<(String, rustright_policy::input_boundary::Declared)> = manifest
                    .entries
                    .iter()
                    .map(|e| (e.path.clone(), rustright_policy::input_boundary::Declared { kind: e.kind.clone(), sha256: e.sha256.clone(), mode: e.mode, size: e.size }))
                    .collect();
                let spec = rustright_policy::input_boundary::validate_spec(&manifest.root, &entries, &attestation.outputs).map_err(|message| coded("RK_INPUT_BOUNDARY_SPEC_INVALID", message))?;
                job.boundary = Some(spec);
            }
            job.attestation = Some(attestation.clone());
        }
        // Root jobs keep their whole output on disk; a nested compiler call's output is part of its root's.
        if parent.is_none() {
            job.output_log = super::super::job::OutputLog::at(self.job_output_dir().join(format!("{id}.log")));
            job.stdout_log = super::super::job::OutputLog::at(self.job_output_dir().join(format!("{id}.stdout.log")));
        }
        job.head_limit = self.config.bounds.output_head_bytes.map(|v| v as usize).unwrap_or(job.head_limit);
        job.tail_limit = self.config.bounds.output_tail_bytes.map(|v| v as usize).unwrap_or(job.tail_limit);
        Ok(job)
    }
}
