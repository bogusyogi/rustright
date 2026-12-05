//! Finish helpers: nested-ledger rows, optional attestation signing & scheduler peak records.
//! Each is a block of `finish` moved out whole. A child of `service` so it reaches `Inner`.

use super::*;

impl Inner {
    // A child of a snapshot-bound adapter root: its row on that root becomes the terminal one.
    pub(super) fn update_nested_ledger_row(&self, job: &Arc<Mutex<Job>>, status: JobState, exit_code: i32) {
        if lock(job).parent_id.is_some() {
            if let Some(root) = self.nested_ledger_root(job) {
                let (child_id, row) = {
                    let live = lock(job);
                    (live.id.clone(), nested_child_row(&live, status.wire(), json!(exit_code)))
                };
                let mut root_live = lock(&root);
                if let Some(position) = root_live.nested_index.get(&child_id).copied() {
                    if let Some(slot) = root_live.nested_children.get_mut(position) {
                        *slot = row;
                    }
                }
            }
        }
    }

    // An attested root: observe the copied input once more, then sign the whole result.
    pub(super) async fn sign_attested_receipt(&self, job: &Arc<Mutex<Job>>, receipt: &mut Value, reap: Option<&ReapReport>, terminal_at: u64, submitted_at: u64) {
        let attested = lock(job).attestation.clone();
        if let (Some(attestation), Some(key)) = (attested, self.attestation_key.clone()) {
            let boundary_started = self.now();
            // B03: the verdict and the digests read before the permit was released, when it was; otherwise read now, under the permit.
            let (early_boundary, early_outputs) = {
                let mut live = lock(job);
                (live.early_boundary.take(), live.early_outputs.take())
            };
            let boundary = match early_boundary {
                Some(boundary) => boundary,
                None => self.boundary_verdict(job, reap).await,
            };
            let outputs = match early_outputs {
                Some(outputs) => outputs,
                None => self.outputs_claim(job, &attestation, reap).await,
            };
            // The boundary is the last post-run check: `postChecks` is final before the payload copies it into `result`.
            complete_post_checks(receipt, Some(&boundary));
            let payload = self.provenance_payload(job, &attestation, &key.key_id, receipt, boundary.clone(), outputs);
            receipt["inputBoundary"] = boundary;
            // GB-104: beside the full envelope, a small claim with nothing private to the host, signed under its own domain, for a public verifier.
            receipt["publication"] = key.publication(rustright_protocol::attestation::publication_payload(&payload));
            receipt["provenance"] = key.envelope(payload);
            // The boundary walk is a diagnostics phase too: the total includes it. The signed payload carries
            // neither timing field, so refreshing them leaves the signature valid.
            let boundary_at = self.now();
            receipt["diagnostics"]["boundaryMs"] = json!(boundary_at.saturating_sub(boundary_started));
            receipt["diagnosticsMs"] = json!(boundary_at.saturating_sub(terminal_at));
            receipt["totalMs"] = json!(boundary_at.saturating_sub(submitted_at));
        }
    }

    // A completed run is a representative measurement. A cancelled or failed one is a truncated peak: a lower bound, which may only raise the highest peak seen for its kind of root.
    pub(super) fn record_observed_peak(&self, status: JobState, terminal_at: u64, observed_key: Option<String>, observed_coarse_key: Option<String>, peak_memory: Option<u64>) {
        if let (Some(key), Some(peak)) = (observed_key, peak_memory) {
            let (peaks, now) = (self.peaks.clone(), terminal_at);
            let completed = status == JobState::Succeeded;
            // The exact cohort, and the coarse series that stays the fallback of every cohort with no history of its own.
            let keys: Vec<String> = std::iter::once(key).chain(observed_coarse_key).collect();
            drop(tokio::task::spawn_blocking(move || {
                for key in keys {
                    let _ = if completed { peaks.record(&key, peak, now) } else { peaks.record_lower_bound(&key, peak, now) };
                }
            }));
        }
    }
}
