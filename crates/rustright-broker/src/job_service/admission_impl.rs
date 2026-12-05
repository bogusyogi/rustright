//! Admission: submit, coalescing, the admission pipeline, rejection records, nested roots, gate snapshot and adapter admission. A child of `service` so it reaches `Inner`.

use super::*;

/// A cancellation request does not finish a job: its process tree and output settlement may still be live.
fn duplicate_cargo(other: &Job, repository: &str, workspace: Option<&str>, job_id: &str, kind: &[String]) -> bool {
    other.build_repository.as_deref() == Some(repository)
        && other.workspace_root.as_deref() == workspace
        && other.parent_id.is_none()
        && other.id != job_id
        && other.shim == "cargo"
        && other.adapter.is_none()
        && other.terminal.is_none()
        && matches!(other.state, JobState::Queued | JobState::Running)
        && command_kind(&other.requested_argv).into_iter().eq(kind.iter().map(String::as_str))
}

impl Inner {
    pub(super) async fn submit_and_watch(
        self: &Arc<Self>,
        agent: &ManagedAgentRequest,
        raw: &Value,
        supplied: Option<String>,
        emit: &Emitter,
        disconnect: &Disconnect,
        watch_after: bool,
    ) -> RkResult<()> {
        if watch_after && self.answer_version_probe(agent, supplied.as_deref(), emit).await {
            return Ok(());
        }
        let id = self.submit(agent, raw, supplied, emit, disconnect, watch_after).await?;
        if watch_after {
            if let Some(id) = id {
                // A job lives as long as a client is attached to it, or for the disconnect grace after the last one
                // leaves: `watch_attached` starts that grace when this connection closes before the job ends.
                self.watch_attached(&id, emit, disconnect, None).await?;
            }
        }
        Ok(())
    }

    /// `cargo -V` and `rustc -vV` from a managed client, answered from the pinned tool digest with no job, no queue wait and no
    /// receipt (docs/BROKER-CONTRACT.md §4). `false` when the request is anything else, or the tool is not registered and
    /// verifiable, or its first run failed: it then takes the ordinary job path.
    pub(super) async fn answer_version_probe(self: &Arc<Self>, agent: &ManagedAgentRequest, supplied: Option<&str>, emit: &Emitter) -> bool {
        let argv = &agent.request.argv;
        if supplied.is_some()
            || agent.adapter.is_some()
            || agent.gate_commit.is_some()
            || agent.class_a.is_some()
            || agent.quiet_lease.is_some()
            || !super::super::version_probe::is_version_probe(&agent.shim, argv)
        {
            return false;
        }
        let (inner, shim, argv) = (self.clone(), agent.shim.clone(), argv.clone());
        let answered = tokio::task::spawn_blocking(move || {
            let tool = inner.config.shims.get(&shim).and_then(|id| lock(&inner.tools).verify(id).ok())?.tool.path;
            let identity = inner.toolchain_identity();
            inner.versions.answer(&identity, &shim, &argv, || inner.run_version_tool(&tool, &argv)).ok()
        })
        .await
        .ok()
        .flatten();
        let Some(answer) = answered else { return false };
        let id = uuid::Uuid::new_v4().to_string();
        // The wire's output event, as every job emits it: the installer's health probe and protocol readers take output
        // only inside a JOB_EVENT (a bare STDOUT is an unknown event), so the cutover's `cargo --version` saw none.
        Self::emit_value(emit, json!({ "type": "JOB_EVENT", "id": id, "event": { "type": "STDOUT", "data": answer.stdout } }));
        Self::emit_value(emit, json!({ "type": "RESULT", "id": id, "exitCode": 0, "status": "SUCCEEDED", "answeredBy": "pinned-tool-digest", "fromMemory": answer.from_memory }));
        true
    }

    /// Runs the verified registered tool once for its version, on the registered toolchain, outside the job machinery: no job,
    /// no scheduler permit, no receipt.
    pub(super) fn run_version_tool(&self, tool: &str, argv: &[String]) -> Result<String, String> {
        let mut command = std::process::Command::new(tool);
        command.args(argv).env_clear().stdin(std::process::Stdio::null());
        rustright_core::spawn::windowless(&mut command);
        for name in ["PATH", "HOME", "USERPROFILE", "SYSTEMROOT"] {
            if let Some(value) = std::env::var_os(name) {
                command.env(name, value);
            }
        }
        if let Some(toolchain) = &self.rustup_toolchain {
            command.env("RUSTUP_TOOLCHAIN", toolchain);
        }
        if let Some(home) = &self.rustup_home {
            command.env("RUSTUP_HOME", home);
        }
        let ran = super::super::snapshot_tree::run_bounded(&mut command, Duration::from_secs(20), 16 * 1024)?;
        if ran.code != Some(0) || !ran.complete || ran.timed_out {
            return Err(format!("{tool} {} did not answer (exit {:?})", argv.join(" "), ran.code));
        }
        let text = String::from_utf8(ran.stdout).map_err(|_| format!("{tool} answered in no text"))?;
        if text.trim().is_empty() {
            return Err(format!("{tool} {} printed nothing", argv.join(" ")));
        }
        Ok(text)
    }

    /// `watch`, then the client-disconnect rule: see [`Self::cancel_if_abandoned`].
    pub(super) async fn watch_attached(self: &Arc<Self>, id: &str, emit: &Emitter, disconnect: &Disconnect, coalesced: Option<Value>) -> RkResult<Value> {
        let outcome = self.watch(id, emit, disconnect, coalesced).await?;
        self.cancel_if_abandoned(id, disconnect);
        Ok(outcome)
    }

    /// A root job whose last attached client has disconnected before the job ended no longer holds the repository's
    /// one slot for ever: after the disconnect grace (`disconnect_grace_ms`; none: at once) without a client coming
    /// back it is cancelled. Called after this client's watch has returned, which closes its subscription, so a
    /// subscription still open belongs to another client (a coalesced or `attach` client), which keeps the job alive.
    ///
    /// Only a gone peer counts: `disconnect` is never set for a client merely detached for being slow. The broker
    /// stopping is never a disconnect (its connections close because it is going away). A delegated child follows
    /// its root, a job past its process (FINALIZING) is left to finish, and a fire-and-forget `SUBMIT` outlives its
    /// watchers.
    pub(super) fn cancel_if_abandoned(self: &Arc<Self>, id: &str, disconnect: &Disconnect) {
        if !*disconnect.borrow() || self.stopping.load(Ordering::SeqCst) {
            return;
        }
        let Some(job) = self.job(id) else { return };
        let abandoned = {
            let live = lock(&job);
            live.parent_id.is_none() && live.terminal.is_none() && live.phase != "FINALIZING" && !live.outlives_clients && !live.subscribers.iter().any(|watcher| !watcher.is_closed())
        };
        if abandoned {
            self.schedule_abandon(&job);
        }
    }

    /// Returns the admitted id, or `None` when a rejection was already emitted. A request that
    /// names its own id (`supplied`) that this broker already holds (live, journaled or ended) is answered with
    /// `SUBMITTED` for that job instead of being admitted twice.
    pub(super) async fn submit(
        self: &Arc<Self>,
        agent: &ManagedAgentRequest,
        raw: &Value,
        supplied: Option<String>,
        emit: &Emitter,
        disconnect: &Disconnect,
        watch_after: bool,
    ) -> RkResult<Option<String>> {
        let id = match supplied.clone() {
            Some(id) => {
                if let Some(existing) = self.existing_submission(&id) {
                    // The same id with other bytes is a conflict, not a retry (GB-74).
                    let fingerprint = serde_json::to_value(agent).map(|value| request_fingerprint(&value)).unwrap_or_default();
                    if let Some(conflict) = self.request_id_conflict(&id, &fingerprint) {
                        return Err(conflict);
                    }
                    Self::emit_value(emit, existing);
                    return Ok(Some(id));
                }
                id
            }
            None => uuid::Uuid::new_v4().to_string(),
        };
        self.admit_request(id, supplied.is_some(), agent, raw, emit, disconnect, watch_after).await
    }

    /// The in-flight job an identical request joins: queued or running, not yet finalizing (a late joiner would be missing from the
    /// receipt being written, and the work it asked for is done), not ending. Read under the table lock the caller holds.
    pub(super) fn coalescing_target(table: &Table, key: &str) -> Option<Arc<Mutex<Job>>> {
        table
            .jobs
            .values()
            .find(|candidate| {
                let candidate = lock(candidate);
                candidate.coalescing_key.as_deref() == Some(key)
                    && matches!(candidate.state, JobState::Queued | JobState::Running)
                    && candidate.phase != "FINALIZING"
                    && candidate.terminal.is_none()
                    && candidate.cancel_reason.is_none()
            })
            .cloned()
    }

    /// Joins `own_id`'s request to the identical in-flight job `existing`. A bare `SUBMIT` completes on `SUBMITTED`: the client then
    /// `WATCH`es the id, as for any other job, and a client reads nothing after that line (E2E L4-01: the whole job used to stream behind
    /// it, and the real client failed "sent event after terminal job response"). The join is told before it and recorded in the job's
    /// history for every watcher. A single-shot `MANAGED_AGENT` streams the job on its own connection.
    pub(super) async fn join_coalesced(self: &Arc<Self>, existing: Arc<Mutex<Job>>, own_id: &str, emit: &Emitter, disconnect: &Disconnect, watch_after: bool) -> RkResult<Option<String>> {
        let (existing_id, state, lane, priority) = {
            let mut live = lock(&existing);
            live.coalesced_clients += 1;
            (live.id.clone(), live.state.wire(), live.lane, live.priority)
        };
        let attached = json!({ "type": "COALESCED", "id": existing_id, "attachedClient": own_id.chars().take(8).collect::<String>() });
        let submitted = json!({ "type": "SUBMITTED", "id": existing_id, "state": state, "lane": lane, "priority": priority, "coalesced": true });
        if !watch_after {
            let note = json!({ "type": "JOB_EVENT", "id": existing_id, "event": { "type": "STDERR", "data": format!("rustright: attached to in-flight identical job {existing_id} (coalesced)\n") } });
            Self::emit_value(emit, note);
            lock(&existing).publish(json!({ "type": "JOB_EVENT", "id": existing_id, "event": attached.clone() }));
            self.log(attached);
            Self::emit_value(emit, submitted);
            return Ok(Some(existing_id));
        }
        Self::emit_value(emit, submitted);
        self.watch_attached(&existing_id, emit, disconnect, Some(attached)).await?;
        Ok(None)
    }

    /// Admits one new request under `id`: normalise, claim the repository, journal, queue.
    #[allow(clippy::too_many_arguments)]
    pub(super) async fn admit_request(
        self: &Arc<Self>,
        id: String,
        supplied: bool,
        agent: &ManagedAgentRequest,
        raw: &Value,
        emit: &Emitter,
        disconnect: &Disconnect,
        watch_after: bool,
    ) -> RkResult<Option<String>> {
        // A pending reap is read again here (rustright#241): a tree a census can now prove gone ends the block without a restart.
        if agent.execution.is_none() && !self.journal.recovered.load(Ordering::SeqCst) && !self.resolve_pending_reaps("admission", Some(Duration::from_secs(10))).await {
            return Err(coded("RK_RECOVERY_PENDING", self.recovery_pending_text()));
        }
        // Counted as open work from here until the job is registered, refused or joined, and for as long as the normalisation it starts still runs
        // (see `admitting`). A root request also holds a durable, identity-bound admission intent (RA-15): written, with the request id and its canonical
        // fingerprint, BEFORE normalisation does anything externally active, so a broker that dies or gives up mid-admission leaves a record that recovery
        // reconciles (never replays). A delegated child carries its parent's durable ownership.
        let mut admitting = AdmittingGuard::enter(self, &id, agent);
        if agent.execution.is_none() {
            loop {
                match admitting.write_intent(agent).await {
                    Err(error) => {
                        drop(admitting);
                        return Err(error);
                    }
                    Ok(IntentReservation::Written) => break,
                    Ok(IntentReservation::Held { holder }) => {
                        // Another admission of this id is open: it never gets work of its own. A different request, or one whose identity is not known, is
                        // refused; the same request waits for the first to conclude and then is told what the first became.
                        let mine = serde_json::to_value(agent).map(|value| request_fingerprint(&value)).unwrap_or_default();
                        if let Some(conflict) = self.request_id_conflict(&id, &mine) {
                            drop(admitting);
                            return Err(conflict);
                        }
                        while holder.upgrade().is_some() {
                            if self.admission_closed() {
                                drop(admitting);
                                return Err(coded("RK_CUTOVER_DRAIN_PENDING", "runtime cutover drain is pending: RustRight broker is stopping"));
                            }
                            tokio::time::sleep(Duration::from_millis(10)).await;
                        }
                        if let Some(existing) = self.existing_submission(&id) {
                            drop(admitting);
                            Self::emit_value(emit, existing);
                            return Ok(Some(id));
                        }
                        // The first admission ended without registering (refused, or its future was dropped): this one takes the identity.
                    }
                }
            }
        }
        // Every admission crosses the stop/restart fence before normalization mutates anything.
        if self.admission_closed() || admitting.epoch_closed() {
            self.log(json!({ "type": "ADMISSION_REFUSED_STOPPING", "id": id, "beforeNormalisation": true }));
            admitting.conclude();
            return Err(coded("RK_CUTOVER_DRAIN_PENDING", "runtime cutover drain is pending: RustRight broker is stopping"));
        }
        // Normalisation resolves the Cargo workspace (a child process), the repository root and the
        // workspace state: all blocking file and process work, so it never runs on an async worker.
        let normalized = {
            let (inner, agent, raw, id) = (self.clone(), agent.clone(), raw.clone(), id.clone());
            // The blocking work holds the admission: the count and the intent outlive a dropped request future until the work ends.
            let work = admitting.work_token();
            // The semaphore is never closed, so `acquire` only waits.
            let _slot = self.normalize_slots.acquire().await.ok();
            tokio::task::spawn_blocking(move || {
                let _work = work;
                inner.normalize(&agent, &raw, &id)
            })
            .await
            .unwrap_or_else(|error| Err(RkError::new(format!("request normalisation failed: {error}"))))
        };
        admitting.past_normalisation();
        let mut job = match normalized {
            Ok(job) => job,
            Err(error) => {
                self.write_rejection(&id, agent, &error);
                admitting.conclude();
                // A changed pinned tool is told to the client as its typed event first (GB-74), then the rejection ends the exchange.
                if let Some(tool_changed) = self.take_tool_change(&id) {
                    Self::emit_value(emit, tool_changed);
                }
                Self::emit_value(
                    emit,
                    json!({
                        "type": "RESULT",
                        "exitCode": 125,
                        "status": "REJECTED",
                        "id": id,
                        "error": error.message,
                        "code": error.code.map(|c| c.as_str()),
                    }),
                );
                return Ok(None);
            }
        };
        job.admission_seq = admitting.sequence();
        let workspace_class = job.exclusive.iter().find(|class| class.starts_with("workspace:")).cloned();
        if let Err(error) = admitting.order_registration(job.build_repository.as_deref(), workspace_class).await {
            self.write_rejection(&id, agent, &error);
            admitting.conclude();
            return Err(error);
        }
        // Identical-request coalescing is opt-in (`coalesceIdenticalRequests`, default false). A build the one-build-per-workspace rule governs (`build_repository`) is never
        // coalesced either: an identical command for the same workspace is refused until the first is cancelled or completed (interface
        // item 20, Adrian 2026-11-04), not attached to it.
        let coalescing_key = job.coalescing_key.clone().filter(|_| self.config.coalesce_identical_requests && job.build_repository.is_none());
        // A first look, before the rest of admission is spent on a request that will join a job. It is only a shortcut: the
        // decision is taken again under the lock that registers the job (below), because identical requests can all be here at once.
        if let Some(existing) = coalescing_key.as_deref().and_then(|key| Self::coalescing_target(&self.table(), key)) {
            admitting.conclude();
            return self.join_coalesced(existing, &job.id, emit, disconnect, watch_after).await;
        }
        let now = self.now();
        let (job_id, lane, priority) = (job.id.clone(), job.lane, job.priority);
        let (deadline_ms, deadline_reason) = self.job_deadline(&job);
        let (build_repository, checkout) = (job.build_repository.clone(), job.repository_root.clone());
        // The repository's same-app policy (`.rustright.json`), read before the table lock is taken.
        let same_app = match (&build_repository, &checkout) {
            (Some(_), Some(root)) => rustright_policy::build_rules::same_app_builds(Path::new(root)),
            _ => Ok(rustright_policy::build_rules::SameAppBuilds::Supersede),
        };
        // A bare `SUBMIT` returns once admitted and nobody need stay attached; `cancelOnDisconnect` opts out.
        job.outlives_clients = !watch_after && !agent.cancel_on_disconnect;
        let job = Arc::new(Mutex::new(job));
        // A child of a snapshot-bound adapter root is listed on that root when it is admitted (rustright#190): found before the table lock, which `job` takes.
        let nested_root = self.nested_ledger_root(&job);
        let mut joins: Option<Arc<Mutex<Job>>> = None;
        'register: {
            let mut table = self.table();
            // The same lock registers the job and decides whether an identical one is already in flight (E2E L4-02: with the
            // lookup and the insertion under separate acquisitions, every request of a burst past normalisation at once missed
            // the others and registered its own job, so identical builds ran twice). The join itself awaits, so it runs after
            // the lock is let go.
            if let Some(existing) = coalescing_key.as_deref().and_then(|key| Self::coalescing_target(&table, key)) {
                joins = Some(existing);
                break 'register;
            }
            // Stopping epoch (BR2): `dispatch` checked `stopping` before normalisation, which can take long. `shutdown` sets the
            // flag before `stop_jobs` takes its census of this table, so a request that reaches the table after that census
            // finds the flag here, under the same lock, and is refused rather than registered as a job nobody drains or stops.
            // Refused before registration; a caller may explicitly submit again after restart.
            if self.admission_closed() || admitting.epoch_closed() {
                drop(table);
                admitting.conclude();
                self.log(json!({ "type": "ADMISSION_REFUSED_STOPPING", "id": job_id }));
                return Err(coded("RK_CUTOVER_DRAIN_PENDING", "runtime cutover drain is pending: RustRight broker is stopping"));
            }
            // Two submits naming one id race here: the second finds the first and gets its job.
            if supplied && table.jobs.contains_key(&job_id) {
                drop(table);
                admitting.conclude();
                let fingerprint = serde_json::to_value(agent).map(|value| request_fingerprint(&value)).unwrap_or_default();
                if let Some(conflict) = self.request_id_conflict(&job_id, &fingerprint) {
                    return Err(conflict);
                }
                if let Some(existing) = self.existing_submission(&job_id) {
                    Self::emit_value(emit, existing);
                }
                return Ok(Some(job_id));
            }
            // One build per repository on this host: checked and claimed under the same lock. Builds from the same
            // checkout queue behind each other (FIFO, through the scheduler's `repository:` exclusive class, #105); only
            // a build from another checkout of the repository is refused.
            if let Some(repository) = &build_repository {
                let busy = table.jobs.values().find_map(|other| {
                    let other = lock(other);
                    (other.build_repository.as_ref() == Some(repository)
                        && other.repository_root != checkout
                        && other.terminal.is_none()
                        && matches!(other.state, JobState::Queued | JobState::Running))
                    .then(|| (other.id.clone(), other.command.clone()))
                });
                if let Some((other_id, other_command)) = busy {
                    drop(table);
                    admitting.conclude();
                    let error = coded(
                        rustright_policy::build_rules::RK_REPOSITORY_BUSY,
                        format!("{}: {repository} already has a build from another checkout on this host (job {other_id}: {other_command}); one build per repository: builds from the same checkout queue, another checkout waits for it or cancels it", rustright_policy::build_rules::RK_REPOSITORY_BUSY),
                    );
                    self.write_rejection(&job_id, agent, &error);
                    Self::emit_value(emit, json!({ "type": "RESULT", "exitCode": 125, "status": "REJECTED", "id": job_id, "error": error.message, "code": error.code.map(|c| c.as_str()) }));
                    return Ok(None);
                }
            }
            // Per Cargo workspace, different commands queue on its one target and an identical command is refused, naming the one already in
            // the pipeline (interface item 20). Gate runs are not special. The broker never cancels or supersedes the existing build: the
            // building agent decides. Adapter roots keep their own classes and are not judged here.
            if let Some(repository) = &build_repository {
                let (my_workspace, my_kind) = {
                    let me = lock(&job);
                    (me.workspace_root.clone(), (me.shim == "cargo" && me.adapter.is_none()).then(|| command_kind(&me.requested_argv).into_iter().map(str::to_owned).collect::<Vec<String>>()))
                };
                use rustright_policy::build_rules::{RK_APP_BUILD_IN_PROGRESS, RK_SAME_APP_POLICY_INVALID};
                let duplicate: Option<(String, String, Option<String>)> = my_kind.as_ref().and_then(|my_kind| {
                    table.jobs.values().find_map(|other_job| {
                        let other = lock(other_job);
                        duplicate_cargo(&other, repository, my_workspace.as_deref(), &job_id, my_kind).then(|| (other.id.clone(), other.command.clone(), other.run.clone()))
                    })
                });
                // `sameAppBuilds` in `.rustright.json` is read only to report a malformed file; every repository follows item 20.
                let refusal = match &same_app {
                    Err(message) => Some(coded(RK_SAME_APP_POLICY_INVALID, format!("{RK_SAME_APP_POLICY_INVALID}: {message}; fix or remove the repository's .rustright.json"))),
                    Ok(_) => duplicate.map(|(other_id, other_command, other_run)| {
                        coded(
                            RK_APP_BUILD_IN_PROGRESS,
                            format!(
                                "{RK_APP_BUILD_IN_PROGRESS}: workspace {} of {repository} already has this command in the pipeline from {} (job {other_id}: {other_command}); wait for it or cancel it",
                                my_workspace.as_deref().unwrap_or(repository.as_str()),
                                other_run.as_deref().map_or_else(|| "a request with no gate run".to_owned(), |run| format!("run {run}"))
                            ),
                        )
                    }),
                };
                if let Some(error) = refusal {
                    drop(table);
                    admitting.conclude();
                    self.write_rejection(&job_id, agent, &error);
                    Self::emit_value(emit, json!({ "type": "RESULT", "exitCode": 125, "status": "REJECTED", "id": job_id, "error": error.message, "code": error.code.map(|c| c.as_str()) }));
                    return Ok(None);
                }
            }
            // Listed before it exists in the table: a finalizing root refuses new children.
            if let Some(root) = &nested_root {
                if !Self::record_nested_child(root, &job) {
                    drop(table);
                    admitting.conclude();
                    let error = coded("RK_PARENT_NOT_ACTIVE", format!("nested parent request is finalizing or already owns {MAX_NESTED_CHILDREN} children"));
                    self.write_rejection(&job_id, agent, &error);
                    Self::emit_value(emit, json!({ "type": "RESULT", "exitCode": 125, "status": "REJECTED", "id": job_id, "error": error.message, "code": error.code.map(|c| c.as_str()) }));
                    return Ok(None);
                }
            }
            table.jobs.insert(job_id.clone(), job.clone());
        }
        if let Some(existing) = joins {
            admitting.conclude();
            let own_id = lock(&job).id.clone();
            return self.join_coalesced(existing, &own_id, emit, disconnect, watch_after).await;
        }
        // Journaled before the client is told it was accepted. A request that cannot be made durable is refused
        // with a typed code rather than accepted without the guarantee.
        // Delegated children (rustc-wrapper, nested `cargo metadata`) belong to their root's run and carry its
        // capability token: they are never journaled.
        let nested = lock(&job).parent_id.is_some();
        let accepted = if nested { Ok(()) } else { self.journal_accept(&job, agent, watch_after).await };
        if let Err(error) = accepted {
            self.table().jobs.remove(&job_id);
            admitting.conclude();
            self.write_rejection(&job_id, agent, &error);
            Self::emit_value(emit, json!({ "type": "RESULT", "exitCode": 125, "status": "REJECTED", "id": job_id, "error": error.message, "code": error.code.map(|c| c.as_str()) }));
            return Ok(None);
        }
        admitting.conclude();
        // Who asked, for which gate run and on which broker: queue load is attributed from the events, not inferred (§4).
        let (requester, parent_gate_run, broker_version) = queued_attribution(agent, &self.runtime.version);
        {
            let mut live = lock(&job);
            live.publish(json!({ "type": "JOB_EVENT", "id": job_id, "event": { "type": "QUEUED", "lane": lane, "priority": priority, "at": iso(now), "requester": requester, "parentGateRun": parent_gate_run, "brokerVersion": broker_version } }));
        }
        self.log(json!({ "type": "QUEUED", "id": job_id, "lane": lane, "command": lock(&job).command, "workspace": lock(&job).workspace_root, "requester": requester, "parentGateRun": parent_gate_run, "brokerVersion": broker_version }));
        self.arm_job_deadline(&job, deadline_ms, deadline_reason);
        // BR7 (rustright#212): a root still QUEUED past the queue deadline ends TIMED_OUT and names what holds it, so a wedged holder
        // never keeps the queue waiting for ever. A delegated child rides on its root's permit and never waits in the queue itself.
        // A root past its permit but not yet started is looked at again every `QUEUE_DEADLINE_RECHECK`, in case it queues again.
        self.arm_queue_deadline(&job, nested);
        self.spawn_supervised(job.clone());
        Self::emit_value(emit, json!({ "type": "SUBMITTED", "id": job_id, "state": "QUEUED", "lane": lane, "priority": priority }));
        Ok(Some(job_id))
    }

    /// Records a receipt for a request rejected before admission.
    /// A tool-registry refusal at admission, keeping its code. A changed tool also keeps its typed `TOOL_CHANGED` event for the
    /// rejection to write (BROKER-CONTRACT GB-74; rustright#202).
    pub(super) fn tool_registry_error(&self, id: &str, error: rustright_policy::ToolRegistryError) -> RkError {
        if let rustright_policy::ToolRegistryError::Changed(changed) = &error {
            let event = &changed.event;
            let typed = json!({
                "type": "TOOL_CHANGED",
                "toolId": event.tool_id,
                "registrationAction": event.registration_action,
                "path": event.path,
                "expectedSha256": event.expected_sha256,
                "observedSha256": event.observed_sha256,
                "reason": event.reason,
            });
            lock(&self.tool_changes).insert(id.to_owned(), typed);
        }
        RkError::from(error)
    }

    /// The typed `TOOL_CHANGED` event admission kept for `id`, once.
    pub(super) fn take_tool_change(&self, id: &str) -> Option<Value> {
        lock(&self.tool_changes).remove(id)
    }

    pub(super) fn write_rejection(&self, id: &str, agent: &ManagedAgentRequest, error: &RkError) {
        let now = iso(self.now());
        let receipt = json!({
            "id": id,
            "state": "REJECTED",
            "status": "REJECTED",
            "command": format!("{} {}", agent.shim, redact_credential_argv(&agent.shim, &agent.request.argv).join(" ")).trim(),
            "workspace": agent.request.workspace,
            "exitCode": 125,
            "signal": null,
            // BR19: refused before any process.
            "reason": error.code.map(|c| c.as_str()).unwrap_or("pre-execution-rejected"),
            "error": error.message,
            // What the id named (GB-74): a later submit under it is judged against this, and one with no fingerprint is UNKNOWN, never equal.
            "requestFingerprint": serde_json::to_value(agent).map(|value| request_fingerprint(&value)).ok().filter(|known| !known.is_empty()),
            "cache": { "mode": "direct", "status": "NOT_APPLICABLE", "delta": null },
            "cancellation": null,
            "coalescedClients": 0,
            "submittedAt": now,
            "terminalAt": now,
            "output": { "bytes": 0, "digest": "", "head": "", "tail": "" },
        });
        let _ = self.state.write_receipt(id, receipt);
        // rustright#221: every admission refusal is on the event log too, not only in its receipt, so a refusal is visible where the broker is watched.
        self.log(json!({
            "type": "ADMISSION_REJECTED",
            "id": id,
            "code": error.code.map(|c| c.as_str()),
            "error": error.message,
            "workspace": agent.request.workspace,
            "command": format!("{} {}", agent.shim, redact_credential_argv(&agent.shim, &agent.request.argv).join(" ")).trim(),
        }));
    }

    /// Roots for a nested request. Access-free requests keep only their real cwd;
    /// otherwise the cwd must sit inside the admitted root's repository, Cargo or managed build roots.
    pub(super) fn nested_roots(
        &self,
        parent: &Arc<Mutex<Job>>,
        capability: &rustright_policy::CommandClassification,
        delegated_compiler: bool,
        delegated_cargo: bool,
        workspace: &str,
    ) -> RkResult<(String, Option<String>)> {
        let canonical = rustright_core::canonicalize(workspace).map_err(|e| RkError::new(format!("workspace cannot be resolved: {e}")))?;
        // The snapshot is taken from the nearest bound ancestor (`snapshot_ancestor`), before any lock on `parent` is held: a child naming an intermediate job is
        // placed exactly as one naming the root.
        let ancestor_snapshot = match self.snapshot_ancestor(parent)? {
            Some(ancestor) => {
                let live = lock(&ancestor);
                live.gate_binding.as_ref().map(|binding| binding.snapshot.to_string_lossy().into_owned())
            }
            None => None,
        };
        if delegated_cargo {
            // A throwaway crate lives outside the parent's checkout; it gets the parent's target, not a workspace.
            // It may sit only in the parent's checkout, temp dirs or target, never anywhere else on disk.
            let parent = lock(parent);
            // A snapshot-bound parent runs in its bound snapshot: the snapshot is a root of its own (rustright#190 D7).
            let snapshot = ancestor_snapshot.as_deref();
            let allowed = [parent.workspace_root.as_deref(), snapshot]
                .into_iter()
                .chain(["TEMP", "TMP", "TMPDIR", "CARGO_TARGET_DIR"].map(|key| parent.execution_environment.get(key).map(String::as_str)))
                .flatten()
                .any(|root| canonical.starts_with(rustright_core::canonicalize(root).unwrap_or_else(|_| PathBuf::from(root))));
            if !allowed {
                return Err(coded(RK_NESTED_CWD_OUTSIDE, format!("{RK_NESTED_CWD_OUTSIDE}: nested cargo cwd must be inside the parent's checkout, temp dir or target")));
            }
            return Ok((canonical.to_string_lossy().into_owned(), parent.workspace_root.clone()));
        }
        if capability.workspace_access == rustright_policy::WorkspaceAccess::None {
            return Ok((canonical.to_string_lossy().into_owned(), None));
        }
        let parent = lock(parent);
        // Roots are compared canonically: the candidate is a realpath, and a configured root may be a symlinked alias.
        let within = |root: &str| {
            let root = rustright_core::canonicalize(root).unwrap_or_else(|_| PathBuf::from(root));
            canonical.starts_with(root)
        };
        // The bound snapshot of a snapshot-bound parent is an allowed root in each branch (rustright#190 D7); the returned workspace root stays the parent's.
        let snapshot = ancestor_snapshot.as_deref();
        let managed_root = delegated_compiler
            && [
                parent.workspace_root.as_deref(),
                snapshot,
                parent.execution_environment.get("CARGO_HOME").map(String::as_str),
                parent.execution_environment.get("CARGO_TARGET_DIR").map(String::as_str),
            ]
            .into_iter()
            .flatten()
            .any(within);
        let same_repository =
            delegated_compiler && parent.repository_root.as_deref().is_some_and(|repository| within(repository) && resolve_repository_root(&canonical).is_ok_and(|resolved| resolved == repository));
        let inside_workspace = !delegated_compiler && (parent.workspace_root.as_deref().is_some_and(within) || snapshot.is_some_and(within));
        if !(managed_root || same_repository || inside_workspace) {
            return Err(coded("RK_NESTED_WORKSPACE_ESCAPE", "nested workspace must remain inside parent repository, Cargo, or managed build roots"));
        }
        Ok((canonical.to_string_lossy().into_owned(), parent.workspace_root.clone()))
    }

    /// The registered adapter a request names, with every check that needs neither job state nor a slot: the registry entry, the grammar of its argv, its
    /// environment, no observed environment, and a real absolute working directory (rustright#190 D2: a snapshot-bound adapter call runs this before the grant
    /// ledger is touched, so a malformed call spends no slot). Pure and idempotent: `normalize` runs it again. `None` for a request that names no adapter.
    pub(super) fn admit_adapter(&self, agent: &ManagedAgentRequest) -> RkResult<Option<(String, rustright_policy::adapter::AdapterSpec)>> {
        Ok(match (agent.shim.as_str(), &agent.adapter) {
            ("adapter", Some(id)) => {
                let spec = self.adapters.get(id).cloned().ok_or_else(|| coded(rustright_policy::adapter::RK_ADAPTER_UNKNOWN, format!("adapter {id:?} is not registered")))?;
                // Only a compile adapter may be nested, and only inside a running compiling Build parent (judged below as `delegated_adapter`).
                if agent.execution.is_some() && !spec.compile {
                    return Err(coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, "an adapter runs only as a root request"));
                }
                // GB-67: a SwiftPM state path from the caller is refused with the canonical route named, before the generic grammar check.
                if spec.tool == "swift" {
                    rustright_policy::adapter::check_swift_state_flags(&agent.request.argv).map_err(|m| coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, m))?;
                }
                rustright_policy::adapter::check_argv(&spec, &agent.request.argv).map_err(|m| coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, m))?;
                rustright_policy::adapter::check_environment(&spec, &agent.request.environment).map_err(|m| coded(rustright_policy::adapter::RK_ADAPTER_ENV_DENIED, m))?;
                if !agent.observed_environment.is_empty() {
                    return Err(coded(rustright_policy::adapter::RK_ADAPTER_ENV_DENIED, "an adapter request carries no observed environment"));
                }
                let cwd = Path::new(&agent.request.workspace);
                let real_dir = std::fs::symlink_metadata(cwd).is_ok_and(|m| m.is_dir() && !m.file_type().is_symlink());
                if !cwd.is_absolute() || !real_dir {
                    return Err(coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, "an adapter's working directory must be an existing, absolute, real directory"));
                }
                // A script runner's script must be a file inside this request's workspace (symlinks resolved, no traversal). Checked again against
                // the directory the job really runs in once that is resolved (`execution_cwd`, below).
                {
                    rustright_policy::adapter::check_script_positional(&spec, &agent.request.argv, cwd).map_err(|m| coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, m))?;
                    if spec.compile || spec.snapshot {
                        rustright_policy::adapter::check_workspace_paths(&spec, &agent.request.argv, cwd).map_err(|m| coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, m))?;
                    }
                }
                // Any adapter that runs the registered `swift` tool: its package must sit inside the admitted workspace.
                if spec.tool == "swift" {
                    rustright_policy::adapter::check_swift_package(&agent.request.argv, cwd).map_err(|m| coded(rustright_policy::adapter::RK_ADAPTER_ARGV_DENIED, m))?;
                }
                Some((id.clone(), spec))
            }
            ("adapter", None) => return Err(coded(rustright_policy::adapter::RK_ADAPTER_UNKNOWN, "shim adapter needs an adapter id")),
            (_, Some(_)) => return Err(coded(rustright_policy::adapter::RK_ADAPTER_UNKNOWN, "an adapter id needs shim adapter")),
            _ => None,
        })
    }
}

#[cfg(test)]
mod duplicate_tests {
    use super::*;

    #[test]
    fn cancelling_build_remains_a_duplicate_until_terminal() {
        let argv = vec!["build".to_owned()];
        let capability = rustright_policy::ThinCommandPolicy::new(&[]).unwrap().classify("cargo", &argv).unwrap();
        let mut existing = Job::new("old".into(), "cargo".into(), argv.clone(), "/work".into(), capability, 0, 1024);
        existing.requested_argv = argv.clone();
        existing.build_repository = Some("repo".into());
        existing.workspace_root = Some("/work".into());
        existing.state = JobState::Running;
        existing.cancel_reason = Some("USER".into());
        assert!(duplicate_cargo(&existing, "repo", Some("/work"), "new", &argv));
        existing.terminal = Some(json!({ "state": "CANCELLED" }));
        assert!(!duplicate_cargo(&existing, "repo", Some("/work"), "new", &argv));
    }

    #[test]
    fn identical_args_in_another_workspace_of_one_app_are_not_a_duplicate() {
        // Step 1B: the duplicate rule is workspace-scoped. Two workspaces of one app running the
        // identical command queue independently; only the same workspace with the same command collides.
        let argv = vec!["build".to_owned()];
        let capability = rustright_policy::ThinCommandPolicy::new(&[]).unwrap().classify("cargo", &argv).unwrap();
        let mut existing = Job::new("old".into(), "cargo".into(), argv.clone(), "/work-a".into(), capability, 0, 1024);
        existing.requested_argv = argv.clone();
        existing.build_repository = Some("repo".into());
        existing.workspace_root = Some("/work-a".into());
        existing.state = JobState::Running;
        assert!(!duplicate_cargo(&existing, "repo", Some("/work-b"), "new", &argv), "another workspace of the same app must not collide");
        assert!(duplicate_cargo(&existing, "repo", Some("/work-a"), "new", &argv), "the same workspace with the same command is a duplicate");
    }
}
