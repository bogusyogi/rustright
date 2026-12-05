//! A job that ended while its process tree was not proven stopped (`REAP_PENDING`) must not close the broker for good (rustright#241).
//!
//! Such a job keeps `tree_unreaped`, its journal record and `recovered == false`, so admission refuses with `RK_RECOVERY_PENDING`. Before this
//! module only a broker restart ever re-read the tree, and a restart was itself refused while the job counted as in flight. The broker now reads
//! the tree again, through the same reaper restart recovery uses ([`Inner::end_predecessor`]: identity check, session/group/lineage census, marked
//! survivors), on every submission it would refuse for that reason and on every periodic tick. A census that succeeds and shows no live process of the
//! job completes the reap: `tree_unreaped` clears, the job's journal record and any unreaped-writer pin it left are released, and `recovered` returns
//! to true once no job of this broker is left unproven (and startup recovery had settled). A tree that still cannot be proven gone (a live process, a census that keeps failing, an identity that cannot
//! be read) changes nothing: the broker stays closed and says why.
//!
//! The job's receipt is NOT rewritten: it stays `FAILED` with its original `reap` record (`REAP_PENDING` and its reason) and `postChecks.failed ==
//! ["snapshot"]`, because the post-exit snapshot verification never ran against a stopped tree and a late proof must not turn into a pass. The late
//! proof is the `JOB_REAP_RESOLVED_LATE` event in the broker log. The gate sees the failed unit and runs it again.

use super::*;

/// How long an unresolved re-read of pending reaps stands before a submission or a spawn causes another one.
const REAP_RECHECK_GAP: Duration = Duration::from_secs(2);

/// How long a queued job waits at its spawn for a closed broker to reopen before it is refused.
const SPAWN_REOPEN_WAIT: Duration = Duration::from_secs(60);

/// How a pending job's tree is read again: from its recorded root, or, for a spawn that was never confirmed, by the job's marker (the value is
/// when the job was accepted, in Unix milliseconds).
enum Probe {
    Tree(ProcessIdentity),
    Marker(u64),
}

/// One job whose terminal outcome exists (or is being written) but whose owned process tree is not proven gone.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(super) struct ReapPending {
    pub id: String,
    pub reason: String,
}

/// Why `job`'s tree is unproven: the reason in its receipt's `reap` record, else why no tree was ever recorded.
pub(super) fn reap_pending_reason(job: &Job) -> String {
    if let Some(reason) = job.terminal.as_ref().and_then(|terminal| terminal.pointer("/receipt/reap/reason")).and_then(Value::as_str) {
        return reason.to_owned();
    }
    if job.spawn_unconfirmed {
        return "spawn-tree-cleanup-unconfirmed".to_owned();
    }
    "process-tree-not-verified".to_owned()
}

/// What `rustright list` says about why the broker is not `READY`: the job and the reason when a reap is pending, else the recovery progress.
pub(super) fn not_ready_reason(pending: &[ReapPending], recovered: u64, total: u64, progress_complete: bool) -> String {
    if !pending.is_empty() {
        return pending.iter().map(|row| format!("job {}: reap pending: {}", row.id, row.reason)).collect::<Vec<_>>().join("; ");
    }
    if !progress_complete {
        return format!("restart recovery in progress: {recovered}/{total} workspaces recovered");
    }
    "predecessor process ownership is unresolved (journal records or unreaped writers remain)".to_owned()
}

/// The sentence for journal records set aside as unreadable (`<journal>/quarantine/`): the one closed state a census cannot end, because a record
/// that cannot be read names no process to look for. It says where the files are and what ends it.
pub(super) fn quarantine_reason(dir: &Path, names: &[String]) -> String {
    format!(
        "{} journal record(s) could not be read and were set aside in {} ({}); the processes of those jobs cannot be looked up. Check that no build of theirs is still running, move the files out of that folder, then restart the broker",
        names.len(),
        dir.display(),
        names.join(", ")
    )
}

impl Inner {
    /// Every job whose tree is not proven gone, by id.
    pub(super) fn reap_pending_rows(&self) -> Vec<ReapPending> {
        let jobs: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().cloned().collect();
        let mut rows: Vec<ReapPending> = jobs
            .iter()
            .filter_map(|job| {
                let live = lock(job);
                live.tree_unreaped.then(|| ReapPending { id: live.id.clone(), reason: reap_pending_reason(&live) })
            })
            .collect();
        rows.sort_by(|a, b| a.id.cmp(&b.id));
        rows
    }

    /// Why new work is refused although the broker answers, or `None` when admission is open: the job and reap reason when a process tree is
    /// unproven, else what recovery is still doing. `health.json`, the health probe and `rustright list` all say this one sentence.
    pub(super) fn admission_block(&self) -> Option<String> {
        let progress = self.recovery.progress();
        if progress.complete && self.journal.recovered.load(Ordering::SeqCst) {
            return None;
        }
        let pending = self.reap_pending_rows();
        if pending.is_empty() && progress.complete {
            if let Some(reason) = self.quarantine_block() {
                return Some(reason);
            }
        }
        Some(not_ready_reason(&pending, progress.recovered, progress.total, progress.complete))
    }

    /// The quarantine sentence when journal records are set aside as unreadable, else `None`. A folder that cannot be listed says nothing here.
    pub(super) fn quarantine_block(&self) -> Option<String> {
        let dir = self.state.journal_dir().join("quarantine");
        let mut names: Vec<String> = std::fs::read_dir(&dir).ok()?.filter_map(|entry| entry.ok()).map(|entry| entry.file_name().to_string_lossy().into_owned()).collect();
        if names.is_empty() {
            return None;
        }
        names.sort();
        names.truncate(8);
        Some(quarantine_reason(&dir, &names))
    }

    /// How many finished jobs still hold admission closed: they closed it and their tree is still unproven. Like `reap_pending_rows` it
    /// locks every job in the table once; the table holds the live jobs and at most `RETAINED_TERMINAL_JOBS` finished ones (plus those still
    /// closing admission), and this runs at most once per `REAP_RECHECK_GAP` per waiter, only while the broker is closed.
    fn jobs_closing_admission(&self) -> usize {
        let jobs: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().cloned().collect();
        jobs.iter()
            .filter(|job| {
                let live = lock(job);
                live.tree_unreaped && live.closed_admission
            })
            .count()
    }

    /// The text of the `RK_RECOVERY_PENDING` refusal: names the job and the reason when a reap is what blocks admission.
    pub(super) fn recovery_pending_text(&self) -> String {
        let base = "broker is reconciling predecessor process ownership; retry after recovery completes";
        let rows = self.reap_pending_rows();
        if rows.is_empty() {
            base.to_owned()
        } else {
            format!("{base}: {}", not_ready_reason(&rows, 0, 0, true))
        }
    }

    /// Reads the tree of every terminal job with an unproven reap again and completes the ones a successful census shows gone; returns whether the
    /// broker is `recovered` afterwards. `wait` bounds how long to wait for another recovery step (`None`: skip when one is running, as the periodic
    /// tick does). Idempotent and cheap when nothing is pending: it returns at once.
    pub(super) async fn resolve_pending_reaps(self: &Arc<Self>, source: &'static str, wait: Option<Duration>) -> bool {
        if self.journal.recovered.load(Ordering::SeqCst) {
            return true;
        }
        if self.stopping.load(Ordering::SeqCst) {
            return false;
        }
        let mut serial = match wait {
            None => match self.recovery_serial.try_lock() {
                Ok(guard) => guard,
                Err(_) => return false,
            },
            Some(limit) => match tokio::time::timeout(limit, self.recovery_serial.lock()).await {
                Ok(guard) => guard,
                Err(_) => return false,
            },
        };
        if self.journal.recovered.load(Ordering::SeqCst) {
            return true;
        }
        // A re-read that just left the broker closed is not repeated for every refused submission behind it: within `REAP_RECHECK_GAP` the
        // answer stands. The periodic tick always reads.
        if source != "timer" && serial.is_some_and(|at| at.elapsed() < REAP_RECHECK_GAP) {
            return false;
        }
        let reopened = self.reread_pending_reaps(source).await;
        *serial = if reopened { None } else { Some(std::time::Instant::now()) };
        reopened
    }

    /// Records when admission closed, once per closure (see `JournalState::closed_since`).
    pub(super) fn note_admission_closed(&self) {
        let _ = lock(&self.journal.closed_since).get_or_insert_with(std::time::Instant::now);
    }

    /// A queued job that reaches its spawn while admission is closed waits for the re-read to reopen it: a re-read every
    /// [`REAP_RECHECK_GAP`] until [`SPAWN_REOPEN_WAIT`] after admission closed. The deadline belongs to the closure, not to the job: the
    /// jobs of one workspace reach their spawn one after another, so a wait of its own for each would hold 150 queued rows for 150 waits
    /// behind a tree that stays unproven. Once the deadline has passed, a job gets one re-read and is refused at once. It holds nothing
    /// another job needs meanwhile (it is the one job of its workspace). Returns whether the broker reopened; `false` also when the
    /// broker is stopping.
    pub(super) async fn reopen_before_spawn(self: &Arc<Self>) -> bool {
        self.reopen_before_spawn_within(SPAWN_REOPEN_WAIT).await
    }

    /// [`Self::reopen_before_spawn`] with the wait given (tests use a short one).
    pub(super) async fn reopen_before_spawn_within(self: &Arc<Self>, wait: Duration) -> bool {
        let deadline = *lock(&self.journal.closed_since).get_or_insert_with(std::time::Instant::now) + wait;
        loop {
            if self.resolve_pending_reaps("spawn", Some(Duration::from_secs(10))).await {
                return true;
            }
            let now = std::time::Instant::now();
            if self.stopping.load(Ordering::SeqCst) || now >= deadline {
                return false;
            }
            tokio::time::sleep(REAP_RECHECK_GAP.min(deadline - now)).await;
        }
    }

    /// The body of [`Inner::resolve_pending_reaps`], run under the recovery lock.
    async fn reread_pending_reaps(self: &Arc<Self>, source: &'static str) -> bool {
        let jobs: Vec<Arc<Mutex<Job>>> = self.table().jobs.values().cloned().collect();
        let mut resolved = false;
        for job in jobs {
            // Which jobs are re-read, and how (review of 07cc516, R7):
            // - A job that closed admission is re-read from the moment it did. That mark is set after the job's own reap attempt, inside its
            //   finish, and the finish never reaps again; it only writes the receipt, which can be retried for an hour. Waiting for the receipt
            //   (`terminal`) would keep the broker closed that long.
            // - Any other unproven job is re-read once it is terminal: until then its finisher may still be reaping.
            // - A spawn that was never confirmed has no recorded tree; it is proven by its marker instead (`reap_unconfirmed_spawn`).
            // A job with a recorded tree always has a readable identity: ownership is stored right after the spawn (run_impl.rs, "Retain identity
            // even if persisting it fails") and `identity_of` needs only its pid.
            let candidate = {
                let live = lock(&job);
                if !live.tree_unreaped || !(live.closed_admission || live.terminal.is_some()) {
                    None
                } else if live.spawn_unconfirmed {
                    live.closed_admission.then(|| (live.id.clone(), Probe::Marker(live.submitted_at)))
                } else {
                    ThinState::identity_of(live.process_ownership.as_ref()).map(|identity| (live.id.clone(), Probe::Tree(identity)))
                }
            };
            let Some((id, probe)) = candidate else { continue };
            let (inner, probe_id) = (self.clone(), id.clone());
            let pid = match &probe {
                Probe::Tree(identity) => Some(identity.pid),
                Probe::Marker(_) => None,
            };
            let state = tokio::task::spawn_blocking(move || match probe {
                Probe::Tree(identity) => inner.end_predecessor(&probe_id, &identity),
                Probe::Marker(accepted_at) => inner.reap_unconfirmed_spawn(&probe_id, accepted_at),
            })
            .await
            .unwrap_or(ReapState::ReapPending);
            if state == ReapState::Reaped {
                let (prior, forget) = {
                    let mut live = lock(&job);
                    let prior = reap_pending_reason(&live);
                    live.tree_unreaped = false;
                    live.closed_admission = false;
                    live.spawn_unconfirmed = false;
                    // The journal record outlived the receipt only because the tree was unproven (`keep_journal`); a nested job has none of its
                    // own. A job whose receipt is not written yet keeps its record: the record is what owes it a durable outcome, and its
                    // finisher removes it once the receipt is down.
                    (prior, live.parent_id.is_none() && live.terminal.is_some())
                };
                if forget {
                    self.journal_forget(&id);
                }
                self.log(json!({ "type": "JOB_REAP_RESOLVED_LATE", "id": id, "pid": pid, "source": source, "priorReason": prior }));
                resolved = true;
            } else if source == "admission" {
                self.log(json!({ "type": "JOB_REAP_STILL_PENDING", "id": id, "pid": pid, "source": source }));
            }
        }
        if resolved {
            // The unreaped-writer pin such a job left is released for a writer proven gone, as the maintenance pass does.
            let inner = self.clone();
            let _ = tokio::task::spawn_blocking(move || inner.state.release_verified_pins(&mut proven_dead_writer)).await;
        }
        // The jobs that closed admission keep it closed until each is proven gone. A job with an unproven tree that did not close it (one with no
        // gate binding) does not keep it closed either: it is named in the status and re-read above, nothing more.
        if self.jobs_closing_admission() > 0 {
            return false;
        }
        // What startup recovery left closed (a predecessor's unsettled record, records set aside as unreadable) is not this re-read's to open:
        // startup recovery itself is run again on the periodic tick (`retry_startup_recovery`, GB-108).
        // Once startup settled, the only thing that closes the broker is a job of its own with an unproven tree, and none is left. Records on
        // disk are not counted here: every queued and running job has one, so "no record on disk" is never true while the broker is in use
        // (the first version of this re-read asked for exactly that and could only reopen an idle broker).
        if !self.journal.startup_settled.load(Ordering::SeqCst) || self.stopping.load(Ordering::SeqCst) {
            return false;
        }
        self.journal.recovered.store(true, Ordering::SeqCst);
        // A job that closed admission between the check and the store must keep the broker closed.
        if self.jobs_closing_admission() > 0 {
            self.journal.recovered.store(false, Ordering::SeqCst);
            return false;
        }
        *lock(&self.journal.closed_since) = None;
        self.log(json!({ "type": "RECOVERY_REAP_RESOLVED", "source": source }));
        true
    }
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;

    fn scratch() -> tempfile::TempDir {
        #[cfg(target_os = "macos")]
        let root = PathBuf::from("/Volumes/D/scratch");
        #[cfg(not(target_os = "macos"))]
        let root = std::env::temp_dir();
        tempfile::Builder::new().prefix("reap-pending-").tempdir_in(root).unwrap()
    }

    fn row(id: &str, reason: &str) -> ReapPending {
        ReapPending { id: id.to_owned(), reason: reason.to_owned() }
    }

    #[test]
    fn not_ready_reason_names_the_job_and_the_reap_reason() {
        let text = not_ready_reason(&[row("3b1f1364", "process-session-enumeration-unavailable")], 33, 33, true);
        assert_eq!(text, "job 3b1f1364: reap pending: process-session-enumeration-unavailable");
        let two = not_ready_reason(&[row("a", "x"), row("b", "y")], 0, 0, true);
        assert_eq!(two, "job a: reap pending: x; job b: reap pending: y");
    }

    #[test]
    fn not_ready_reason_without_a_pending_reap_says_what_else_is_open() {
        assert_eq!(not_ready_reason(&[], 3, 10, false), "restart recovery in progress: 3/10 workspaces recovered");
        assert!(not_ready_reason(&[], 10, 10, true).contains("unresolved"));
    }

    #[test]
    fn the_quarantine_sentence_names_the_folder_the_files_and_the_way_out() {
        let text = quarantine_reason(Path::new("/data/queued/quarantine"), &["a.json.corrupt".to_owned()]);
        assert!(text.starts_with("1 journal record(s) could not be read and were set aside in /data/queued/quarantine (a.json.corrupt)"), "{text}");
        assert!(text.contains("move the files out of that folder, then restart the broker"), "{text}");
    }

    #[test]
    fn admission_json_says_open_or_closed_with_the_reason() {
        assert_eq!(super::super::admission_json(None), json!({ "open": true }));
        assert_eq!(super::super::admission_json(Some("job a: reap pending: x".to_owned())), json!({ "open": false, "reason": "job a: reap pending: x" }));
    }

    /// A terminal job whose receipt says its reap is pending, over the real, already-exited root `child`.
    fn pending_job(service: &JobService, root: &Path, child_pid: u32, start_ms: Option<u64>) -> Arc<Mutex<Job>> {
        let id = uuid::Uuid::new_v4().to_string();
        let raw = json!({
            "protocol":rustright_protocol::BUILD_CONTROL_PROTOCOL, "runtime":SOURCE_RUNTIME_IDENTITY.clone(), "id":id,
            "shim":"adapter", "adapter":"held-marker",
            "request":{"frontend":"adapter","argv":[root.join("unused-marker")],"workspace":root,"environment":{}}
        });
        let request: ManagedAgentRequest = serde_json::from_value(raw.clone()).unwrap();
        let job = Arc::new(Mutex::new(service.inner.normalize(&request, &raw, &id).unwrap()));
        {
            let mut live = lock(&job);
            live.state = JobState::Failed;
            live.phase = "TERMINAL";
            live.tree_unreaped = true;
            live.closed_admission = true;
            live.process_ownership = Some(json!({ "pid": child_pid, "startTimeMs": start_ms, "processGroupId": child_pid }));
            live.terminal = Some(json!({
                "type": "RESULT", "id": id, "exitCode": 125, "status": "FAILED",
                "receipt": { "id": id, "state": "FAILED", "reap": { "status": "REAP_PENDING", "reaped": false, "escalated": false, "reason": "process-session-enumeration-unavailable" } }
            }));
        }
        let key = lock(&job).id.clone();
        service.inner.table().jobs.insert(key, job.clone());
        job
    }

    async fn ready(service: &JobService) {
        tokio::time::timeout(Duration::from_secs(10), async {
            while !service.inner.journal.recovered.load(Ordering::SeqCst) {
                tokio::time::sleep(Duration::from_millis(5)).await;
            }
        })
        .await
        .expect("startup recovery finishes");
    }

    #[tokio::test]
    async fn a_pending_reap_whose_tree_is_gone_resolves_without_a_restart_and_the_broker_is_ready_again() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        // A real root that has run and been reaped: its pid names no process, so a census of its session finds nothing.
        let mut child = std::process::Command::new("/bin/sh").args(["-c", "exit 0"]).spawn().unwrap();
        let identity = rustright_process::process_identity(child.id());
        child.wait().unwrap();
        let job = pending_job(&service, &root, identity.pid, identity.start_time_ms);
        let id = lock(&job).id.clone();
        // What `finish_claimed` does for a gate-bound job: recovered goes false and the receipt says the reap is pending.
        service.inner.journal.recovered.store(false, Ordering::SeqCst);
        assert_eq!(service.inner.reap_pending_rows(), vec![row(&id, "process-session-enumeration-unavailable")]);
        let status = service.inner.broker_status();
        assert_eq!(status["phase"], "INITIALIZING");
        assert_eq!(status["reason"], format!("job {id}: reap pending: process-session-enumeration-unavailable"));
        assert_eq!(status["reapPending"][0]["id"], id.as_str());
        // What health.json and the health probe say: closed, with the same sentence.
        assert_eq!(service.inner.admission_block().as_deref(), Some(format!("job {id}: reap pending: process-session-enumeration-unavailable").as_str()));
        let blocked = service.inner.recovery_pending_text();
        assert!(blocked.contains(&id) && blocked.contains("reap pending: process-session-enumeration-unavailable"), "{blocked}");

        assert!(service.inner.resolve_pending_reaps("test", Some(Duration::from_secs(30))).await, "a census that shows the session empty resolves the reap");
        assert!(!lock(&job).tree_unreaped);
        assert!(service.inner.journal.recovered.load(Ordering::SeqCst));
        assert_eq!(service.inner.broker_status()["phase"], "READY");
        assert_eq!(service.inner.admission_block(), None);
        assert!(service.inner.reap_pending_rows().is_empty());
        // The receipt is the one the job ended with: the late proof never turns a failed, unverified snapshot into a pass.
        assert_eq!(lock(&job).terminal.as_ref().unwrap()["receipt"]["state"], "FAILED");
        service.shutdown().await;
    }

    /// A real root that has run and been reaped, as a job that closed admission: its pid names no process, so a census finds nothing.
    fn exited_closer(service: &JobService, root: &Path) -> Arc<Mutex<Job>> {
        let mut child = std::process::Command::new("/bin/sh").args(["-c", "exit 0"]).spawn().unwrap();
        let identity = rustright_process::process_identity(child.id());
        child.wait().unwrap();
        let job = pending_job(service, root, identity.pid, identity.start_time_ms);
        service.inner.journal.recovered.store(false, Ordering::SeqCst);
        job
    }

    #[tokio::test]
    async fn the_broker_reopens_while_another_job_is_queued_with_its_record_on_disk() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        let stuck = exited_closer(&service, &root);
        // The shape of a gate run: another root is queued behind the stuck one, and like every admitted job it has a journal record.
        let other = pending_job(&service, &root, 1, None);
        let other_id = {
            let mut live = lock(&other);
            live.state = JobState::Queued;
            live.phase = "QUEUED";
            live.terminal = None;
            live.tree_unreaped = false;
            live.closed_admission = false;
            live.id.clone()
        };
        service.inner.state.journal_write(&rustright_state::JournalRecord::new(other_id.clone(), service.inner.state.journal_next_seq(), 0, json!({}))).unwrap();
        assert!(!super::super::journal_impl::drain_census(&service.inner).unwrap().is_empty(), "the queued job's record is on disk");

        assert!(service.inner.resolve_pending_reaps("test", Some(Duration::from_secs(30))).await, "records of jobs still in flight do not keep the broker closed");
        assert!(!lock(&stuck).tree_unreaped);
        assert_eq!(service.inner.broker_status()["phase"], "READY");

        service.inner.state.journal_remove(&other_id).unwrap();
        {
            let mut live = lock(&other);
            live.state = JobState::Cancelled;
            live.phase = "TERMINAL";
            live.terminal = Some(json!({ "receipt": {} }));
        }
        service.shutdown().await;
    }

    #[tokio::test]
    async fn a_queued_job_at_its_spawn_waits_for_the_broker_to_reopen_instead_of_failing() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        let stuck = exited_closer(&service, &root);
        // For the first three seconds the stuck job cannot be read (no recorded tree); then it can. A refusal at once would have failed the row.
        let ownership = lock(&stuck).process_ownership.take();
        let later = stuck.clone();
        tokio::spawn(async move {
            tokio::time::sleep(Duration::from_secs(3)).await;
            lock(&later).process_ownership = ownership;
        });
        let started = std::time::Instant::now();
        assert!(service.inner.reopen_before_spawn().await, "the wait ends when the re-read proves the job gone");
        assert!(started.elapsed() >= Duration::from_secs(3), "it waited for the job to become readable");
        assert_eq!(service.inner.broker_status()["phase"], "READY");
        service.shutdown().await;
    }

    #[tokio::test]
    async fn an_unproven_job_that_did_not_close_admission_does_not_keep_it_closed() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        exited_closer(&service, &root);
        // A job with no gate binding whose tree cannot be proven gone (the test process itself): it never closed admission.
        let identity = rustright_process::process_identity(std::process::id());
        let bystander = pending_job(&service, &root, identity.pid, identity.start_time_ms);
        let bystander_id = {
            let mut live = lock(&bystander);
            live.closed_admission = false;
            live.id.clone()
        };
        assert!(service.inner.resolve_pending_reaps("test", Some(Duration::from_secs(30))).await);
        assert_eq!(service.inner.broker_status()["phase"], "READY");
        assert!(lock(&bystander).tree_unreaped, "it is still unproven");
        assert_eq!(service.inner.reap_pending_rows().into_iter().map(|row| row.id).collect::<Vec<_>>(), vec![bystander_id], "and still named");
        service.shutdown().await;
    }

    #[tokio::test]
    async fn what_startup_recovery_left_closed_is_not_reopened_by_the_re_read() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        let stuck = exited_closer(&service, &root);
        // As after a start whose recovery found a predecessor's record it could not settle.
        service.inner.journal.startup_settled.store(false, Ordering::SeqCst);
        assert!(!service.inner.resolve_pending_reaps("test", Some(Duration::from_secs(30))).await);
        assert!(!lock(&stuck).tree_unreaped, "the job itself is proven gone");
        assert!(!service.inner.journal.recovered.load(Ordering::SeqCst), "the broker stays closed for what startup found");
        service.shutdown().await;
    }

    #[tokio::test]
    async fn startup_recovery_that_did_not_settle_is_run_again_and_opens_the_broker_without_a_restart() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        // A predecessor's record whose root is still alive and is no tree of its own (it shares this test's session): the reap cannot prove it
        // gone and signals nothing.
        let mut child = std::process::Command::new("/bin/sleep").arg("60").spawn().unwrap();
        let id = uuid::Uuid::new_v4().to_string();
        let mut record = rustright_state::JournalRecord::new(id.clone(), service.inner.state.journal_next_seq(), 0, json!({}));
        record.started = true;
        record.process = Some(rustright_process::process_identity(child.id()));
        service.inner.state.journal_write(&record).unwrap();
        // As at a start: nothing settled, no pass made yet.
        let journal = &service.inner.journal;
        for flag in [&journal.recovered, &journal.startup_settled, &journal.startup_attempted] {
            flag.store(false, Ordering::SeqCst);
        }
        let state = || (journal.startup_attempted.load(Ordering::SeqCst), journal.startup_settled.load(Ordering::SeqCst), journal.recovered.load(Ordering::SeqCst));
        service.inner.retry_startup_recovery().await;
        assert_eq!(state(), (false, false, false), "nothing is repeated before the first pass has ended");
        service.inner.recover_journal().await;
        assert_eq!(state(), (true, false, false), "the first pass could not settle the record: the broker is closed");
        assert_ne!(service.inner.broker_status()["phase"], "READY");
        service.inner.retry_startup_recovery().await;
        assert_eq!(state(), (true, false, false), "the root is still alive: a repeat changes nothing");
        assert!(rustright_process::is_same_process(&record.process.unwrap()), "and the unproven root was not signalled");
        // The root ends on its own. The next repeat proves it gone, writes the interrupted outcome, and the broker opens: no restart.
        child.kill().unwrap();
        child.wait().unwrap();
        service.inner.retry_startup_recovery().await;
        assert_eq!(state(), (true, true, true));
        assert_eq!(service.inner.broker_status()["phase"], "READY");
        assert!(super::super::journal_impl::drain_census(&service.inner).unwrap().is_empty(), "the record is gone");
        assert_eq!(service.inner.state.receipt(&id).unwrap().unwrap()["state"], "INTERRUPTED");
        service.shutdown().await;
    }

    #[tokio::test]
    async fn a_finished_job_with_an_unproven_tree_is_never_evicted_by_the_jobs_that_finish_after_it() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        let stuck = pending_job(&service, &root, 1, None);
        let stuck_id = lock(&stuck).id.clone();
        service.inner.retire(&stuck_id);
        // What follows a pending reap: every job queued behind it is refused and finishes at once, far more of them than the table retains.
        let mut later = Vec::new();
        for _ in 0..RETAINED_TERMINAL_JOBS + 6 {
            let job = pending_job(&service, &root, 1, None);
            let id = {
                let mut live = lock(&job);
                live.tree_unreaped = false;
                live.id.clone()
            };
            service.inner.retire(&id);
            later.push(id);
        }
        assert_eq!(service.inner.reap_pending_rows().into_iter().map(|row| row.id).collect::<Vec<_>>(), vec![stuck_id.clone()], "the re-read still finds the job that holds the broker closed");
        {
            let table = service.inner.table();
            assert!(table.jobs.contains_key(&stuck_id));
            assert!(!table.jobs.contains_key(&later[0]), "an ordinary finished job is still evicted");
            assert!(table.jobs.contains_key(later.last().unwrap()));
            assert_eq!(table.terminal_order.len(), RETAINED_TERMINAL_JOBS, "the bound holds: the unproven job is one of the retained");
        }
        service.shutdown().await;
    }

    #[tokio::test]
    async fn a_pending_reap_whose_tree_cannot_be_proven_gone_stays_closed_with_its_reason() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        // The test process itself is a live process that is not the root of a tree of its own: the reaper refuses to prove it gone and never signals it.
        let identity = rustright_process::process_identity(std::process::id());
        let job = pending_job(&service, &root, identity.pid, identity.start_time_ms);
        service.inner.journal.recovered.store(false, Ordering::SeqCst);
        assert!(!service.inner.resolve_pending_reaps("test", Some(Duration::from_secs(30))).await);
        assert!(lock(&job).tree_unreaped, "a live process keeps the reap pending");
        assert!(!service.inner.journal.recovered.load(Ordering::SeqCst));
        assert_eq!(service.inner.broker_status()["phase"], "INITIALIZING");
        service.shutdown().await;
    }

    #[tokio::test]
    async fn a_spawn_that_was_never_confirmed_is_proven_gone_by_a_scan_for_the_jobs_marker() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        let job = pending_job(&service, &root, 1, None);
        {
            let mut live = lock(&job);
            live.process_ownership = None;
            live.spawn_unconfirmed = true;
        }
        service.inner.journal.recovered.store(false, Ordering::SeqCst);
        // No process on this host carries this job's id as its marker: the scan completes, finds none, and that is the proof.
        assert!(service.inner.resolve_pending_reaps("test", Some(Duration::from_secs(30))).await);
        assert!(!lock(&job).tree_unreaped && !lock(&job).closed_admission);
        assert_eq!(service.inner.broker_status()["phase"], "READY");
        service.shutdown().await;
    }

    #[tokio::test]
    async fn a_job_that_closed_admission_is_re_read_before_its_receipt_is_written_and_keeps_its_journal_record() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        let stuck = exited_closer(&service, &root);
        // Its finisher is still writing the receipt (which can be retried for an hour): no terminal record yet, and its journal record is owed.
        let id = {
            let mut live = lock(&stuck);
            live.terminal = None;
            live.id.clone()
        };
        service.inner.state.journal_write(&rustright_state::JournalRecord::new(id.clone(), service.inner.state.journal_next_seq(), 0, json!({}))).unwrap();
        assert!(service.inner.resolve_pending_reaps("test", Some(Duration::from_secs(30))).await, "the broker does not wait for the receipt to reopen");
        assert!(service.inner.state.journal_read(&id).unwrap().is_some(), "the record stays until the receipt is written");
        service.inner.state.journal_remove(&id).unwrap();
        lock(&stuck).terminal = Some(json!({ "receipt": {} }));
        service.shutdown().await;
    }

    #[tokio::test]
    async fn jobs_queued_behind_a_tree_that_stays_unproven_share_one_wait() {
        let dir = scratch();
        let root = std::fs::canonicalize(dir.path()).unwrap();
        let service = super::super::held_spawn_tests::service(&root, Arc::new(crate::job_service::ContainedRunner)).await;
        ready(&service).await;
        // The test process itself: live, never provable gone, never signalled.
        let identity = rustright_process::process_identity(std::process::id());
        pending_job(&service, &root, identity.pid, identity.start_time_ms);
        service.inner.journal.recovered.store(false, Ordering::SeqCst);
        let wait = Duration::from_secs(3);
        let started = std::time::Instant::now();
        // Three jobs of one workspace reach their spawn one after another.
        assert!(!service.inner.reopen_before_spawn_within(wait).await);
        let first = started.elapsed();
        assert!(!service.inner.reopen_before_spawn_within(wait).await);
        assert!(!service.inner.reopen_before_spawn_within(wait).await);
        let all = started.elapsed();
        assert!(first >= wait, "the first waits out the closure's deadline ({first:?})");
        assert!(all < wait * 2, "the next two are refused at once, not after a wait each ({all:?})");
        service.shutdown().await;
    }
}
