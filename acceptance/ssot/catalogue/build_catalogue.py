"""Rebuild the reviewable acceptance catalogue from the pinned source audit.

This file specifies independent expected behavior. It does not implement the
gate, execute a journey, or turn a source reference into passing evidence.
"""
from pathlib import Path
import collections
import copy
import hashlib
import json

HERE = Path(__file__).resolve().parent
SOURCE = HERE.parents[1] / "original-source"
if not SOURCE.is_dir():
    SOURCE = HERE.parents[1] / "source-audit"
if not SOURCE.is_dir():
    SOURCE = HERE.parents[2] / "source-audit"
MAIN = json.loads((SOURCE / "SSOT-215-Matrix.json").read_text())
ANNEX = json.loads((SOURCE / "SSOT-Annex-77.json").read_text())

# This is the current delivery selection, not a rewrite of the historical
# 53-repository audit. A repository's inclusion does not qualify every product,
# platform or build language found in that repository.
DELIVERY_SCOPE = {
    "repositories": ["heardright", "coderight", "pulse", "genright", "postright", "mailright", "viewright", "CutRight", "scraperight", "rightpass", "playright", "ember", "swiftright", "legion"],
    "repository_ids": [
        "bogusyogi/heardright", "bogusyogi/coderight", "bogusyogi/pulse", "bogusyogi/genright", "bogusyogi/postright",
        "bogusyogi/mailright", "bogusyogi/viewright", "bogusyogi/CutRight", "bogusyogi/scraperight", "bogusyogi/rightpass",
        "Orthic-Labs/playright", "Orthic-Labs/ember", "Orthic-Labs/swiftright", "Orthic-Labs/legion",
    ],
    "primary": ["pulse", "coderight", "heardright"],
    "primary_repository_ids": ["bogusyogi/pulse", "bogusyogi/coderight", "bogusyogi/heardright"],
    "adapters": ["cargo", "go", "node"],
    "deferred_adapters": ["swift", "gradle", "cmake", "python", "custom"],
    "gate_related_rightkit_transfer": "current_delivery",
    "gate_related_rightkit_responsibilities": ["entry", "preflight", "plan_generation", "workflow_generation", "build_admission", "stored_outcome_admission", "qualification_admission"],
    "broad_rightkit_language_migration": "after_gate_and_selected_real_app_acceptance",
    "qualification_unit": "selected product and its required execution/dependency closure, not the whole repository name",
    "unsupported_selected_product_policy": "Explicitly refuse or report blocked/unqualified products needing a deferred adapter. Never silently omit them or claim that the entire repository is qualified.",
    "native_helper_policy": "Native helpers and generated assets already required by a selected Cargo/Tauri/Go/Node product remain required inputs and execution dependencies. Deferring a generic CMake, Swift or Gradle adapter does not remove those dependencies.",
    "swiftright_scope": "SwiftRight contains a Swift SDK and a Rust Windows renderer. Qualifying its selected Cargo renderer does not qualify the Swift SDK, mobile products or other unsupported products.",
    "rightpass_identity": "The selected app is bogusyogi/rightpass. Orthic-Labs/RightPass is the separate architecture-only repository and is not an app adoption target in this delivery.",
    "adoption_policy": "Verify adoption per selected product. The 53-repository inventory and former 30-active-repository set are reference inventories, not blanket prerequisites for this delivery or independent authorized work.",
    "reference_inventory_repositories": 53,
    "selected_repository_count": 14,
    "authority": "Latest explicit user delivery-scope correction, carried into this catalogue without changing historical SSOT text or dispositions.",
}

# group: family, execution kind, positive, single negative fault, expected safe
# response, independently observable oracle. An invalid cache is not invariably
# an invalid request: safe recomputation is an acceptable specified response.
PAIRS = {
"A01": ("T10", "documentary", "Apply the latest dated owner ruling to a prepared action without reopening settled authority.", "Substitute an older conflicting ruling for the later explicit instruction.", "Flag the contradiction with both dated sources; do not add a runtime approval barrier.", "Review the action and dated instructions; binary output cannot prove agent compliance."),
"A02": ("T10", "evidence", "Load a protected requirement inventory with independently stated expected outcomes and complete assertion bindings.", "Delete one required assertion binding while retaining its requirement name.", "Catalogue validation identifies the exact missing binding; the requirement cannot be called covered.", "Compare stable requirement and assertion IDs against the independently reviewed catalogue, not gate-generated expected values."),
"A03": ("T10", "evidence", "Evaluate evidence whose candidate, test-source digest and protected case inventory match the selected run.", "Replace the tested candidate digest while preserving the passing result entries.", "Evidence admission refuses the changed identity and leaves candidate qualification incomplete.", "Independently hash candidate and test sources and compare the complete required case set."),
"A04": ("T10", "evidence", "Run a known-valid control, inject one fault, and observe execution of the named intended assertion.", "Replace the intended refusal with an unrelated missing-prerequisite failure.", "The negative test fails as an invalid witness; an unrelated nonzero exit cannot count as detection.", "Check successful baseline, named assertion, single mutation identity, expected cause and nonzero selected-case count."),
"A05": ("T10", "evidence", "Admit a claim bound to the exact candidate, platform, run, attempt, source and artifact hashes.", "Import a passing report from a different candidate or platform.", "Retain the report as historical evidence and withhold the current claim.", "Compare actual identities and scope; never transfer an old green result by test name alone."),
"A06": ("T10", "evidence", "Aggregate every selected required checkpoint, including independent failures and blocked dependent phases.", "Omit one mandatory checkpoint from an otherwise passing report.", "Report missing evidence and fail complete qualification without rerunning unrelated successful work.", "Set equality between selected manifest cases and terminal outcomes, with blocked/skipped states distinct from pass."),
"A07": ("T2", "journey", "Build and execute a small fixture covering the selected Cargo, Go and Node product capabilities through the actual packaged entry and generated plan.", "Remove one required in-scope fixture product while retaining a green engine-only report.", "Shared candidate qualification remains incomplete for that selected product; unrelated repositories and deferred generic adapters do not become delivery prerequisites.", "Inspect the generated plan and execute its real final products; independently compare the selected Cargo/Go/Node capability list and preserve required native helper dependencies."),
"A08": ("T10", "host", "Record the actual runner identity and successfully access an allowed owned test directory without elevation.", "Deny that same directory to the selected identity.", "Report a scoped host prerequisite failure, without inferring a general outage or gate defect.", "OS identity and access observation from that host; redact secrets and retain no fabricated machine result."),
"B01": ("T1", "journey", "Install/unpack the single candidate distribution and enter through its production lookup path.", "Replace the resolved engine bytes while leaving its declared pin unchanged.", "Refuse before producer, installer or dispatch starts and identify the binary identity mismatch.", "Hash and observe the executable actually launched. A compatibility alias may only locate the same implementation."),
"B02": ("T8", "journey", "Generate a mixed app plan and workflow twice, preserving every declared product-specific check.", "Delete one required app check from the generated workflow or plan.", "Semantic comparison rejects the exact missing node before any work.", "Compare independently listed products/checks plus canonical generated bytes and actual selected commands."),
"B03": ("T2", "journey", "Build real Go-only, Node-only and mixed Rust/Node fixtures through capability discovery.", "Remove the discovered nested Rust producer from the mixed fixture plan.", "Reject incomplete product coverage before execution; never require Cargo for the Go-only control.", "Real output execution and named tests for each selected capability, with discovered manifest paths retained."),
"B04": ("T10", "journey", "Qualify an isolated candidate with its own supported parser while leaving the installed distribution untouched.", "Make the candidate declaration malformed after the older parser has independently rejected the newer valid shape.", "The candidate fails its own admission and cannot replace the installed pin; the old parser does not veto isolated proof.", "Run both parser versions and independently hash installed bytes and state before and after."),
"B05": ("T1", "journey", "Invoke preflight, compile, ci and ci-only with a valid exact commit and selected nested workspace.", "Use a nonexistent commit in the otherwise valid invocation.", "Return the specific source-selection error with zero job, producer or dispatch side effects.", "Observe actual argv, selected Git commit/tree, returned scope and independent process/dispatch counters."),
"B06": ("T7", "journey", "Compile through the admitted producer, then run a normal prebuilt test outside the Rust lease.", "Make the prebuilt test spawn an unauthorized Rust compiler and swallow its exit status.", "The test outcome is refused even if its parent exits zero; no usable unauthorized product is produced.", "Observe real compiler children, authority refusal and output paths, not only a wrapper return value."),
"B07": ("T1", "journey", "Resolve the complete valid locked dependency graph offline without compilation.", "Add one workspace member/dependency to committed manifests without updating the lock.", "Fail before compile with a stale-lock/dependency-resolution reason; a later supported refresh restores success.", "Use the real language resolver and complete discovered manifests, not metadata --no-deps or JSON parsing alone."),
"C01": ("T1", "journey", "Run the pinned standard before any app-supplied preflight or producer command.", "Change the pinned standard bytes without updating the admitted digest.", "Refuse before untrusted commands, builds, packaging or dispatch.", "Independent process order and checker digest plus zero downstream start counters."),
"C02": ("T1", "journey", "Check all route-applicable static prerequisites on a fully valid fixture without invoking a compiler.", "Remove one declared required command from its expected path.", "Name the missing command before expensive work; unrelated release-only prerequisites do not block compile.", "Compare the independently enumerated prerequisite set and real command-start ledger."),
"C03": ("T7", "journey", "Accept a diagnostic-only string and the exact permitted reviewed build-script bytes.", "Add an actual forbidden target lookup beside a harmless diagnostic string.", "Reject the actual prohibited behavior with its specific rule, without rejecting the harmless control.", "Syntax-aware real source controls and exact-byte exception identity; no repository-wide filename waiver."),
"C04": ("T3", "journey", "Build a product with a tracked include/path dependency and an unrelated workspace control.", "Remove the real include/path dependency from the declared or generated input closure.", "Refuse the unsound plan before work, or prove discovery restores the dependency; a later edit invalidates only its dependents.", "Independently known read graph, observed command starts and actual output bytes."),
"C05": ("T7", "journey", "Start two allowed consumers of one missing tool pin and share one completed verified installation.", "Interrupt the first installer before its completion marker/digest is durable.", "The successor recovers safely without consuming partial bytes or overlapping installers.", "Real installer process/lock observations and independently verified installed hashes; no preflight installation."),
"C06": ("T3", "journey", "Produce frontend assets above a nested crate within the owned root and verify every actual product.", "Delete one setup product while retaining its success marker.", "Invalidate setup success and repair/refuse before consumption; the marker alone cannot authorize a hit.", "Resolve actual owned paths and independently hash products and unchanged committed source."),
"C07": ("T9", "journey", "Compile a native product without release credentials; then admit the applicable packaging stage with its own prerequisites.", "Remove one release-only prerequisite for the packaging request.", "Packaging fails specifically before its effects while ordinary compile remains valid.", "Separate stage prerequisites, actual process starts and artifact-stage identity."),
"D01": ("T1", "journey", "Select an immutable commit and build the exact tracked contents without needing origin/main.", "Move the caller's HEAD after the request has selected its commit.", "Build the original selected tree or explicitly refuse; never silently mix revisions or change the caller checkout.", "Git tree/object identities and independently hashed source/output content before and after."),
"D02": ("T3", "journey", "Cold-build once, repeat warm, and repeat after moving the same qualified gate installation.", "Change only an incidental request correlation label.", "The valid request still reuses compatible results; additional producer/compiler starts make the negative assertion fail.", "Count actual work excluding tool version/identity probes; compare verified outputs and effective inputs."),
"D03": ("T3", "journey", "Reuse a warm result under the same effective compiler, linker, profile, features and flags.", "Replace the compiler executable at the same path with different bytes.", "Invalidate the affected result or refuse unknown tool identity; never silently reuse incompatible output.", "Hash actual tools/configuration independently and observe affected work, not declared version text alone."),
"D04": ("T3", "journey", "Build two independent workspaces and a dependent product; edit one owned leaf input.", "Change one recorded product's bytes without changing its size or modification time.", "Invalidate the corrupt product and its dependents only; unrelated outcomes remain reusable.", "Independent content digests and exact producer/dependent start set."),
"D05": ("T3", "journey", "Build two workspaces sharing one compatible dependency using a shared intermediate directory and private finals.", "Give the second request an incompatible feature/profile unit while retaining the first unit's apparent identity.", "Compile or reject the incompatible unit; never consume the incompatible cached product.", "Actual Cargo unit identities/artifact events and compiler ancestry, with shared BUILD_BUILD_DIR and private TARGET_DIR paths."),
"D06": ("T3", "hosted", "Runner A saves; runner B restores, changes input and saves B; runner C restores the B state and builds warm.", "Point the cache-save step at a retired directory while leaving the advertised cache key intact.", "The three-runner witness fails for absent/wrong restored bytes or avoidable real compilation.", "Actual hosted cache IDs/keys/sizes, distinct runner IDs, restored file hashes and real compiler units."),
"D07": ("T3", "journey", "Observe real helper invocations for equal operations on small and larger source trees.", "Introduce one per-file Git query in the candidate helper path.", "The observer reports the repeated-query regression even if wall time happens to remain small.", "Delegating Git/tool observation with operation purposes; no invented universal timing threshold."),
"D08": ("T4", "journey", "Hold a real shared checkout use pin while trimming a separate eligible idle checkout.", "Remove a private output and attempt to evict its still-live shared checkout.", "Keep live data; trim only eligible idle data; after release, a waiting request progresses once.", "Observed use-pin ownership, actual directory contents and successor completion."),
"E01": ("T4", "journey", "Submit real Rust work in two repos/homes and permit independent preflight/Go QA to progress.", "Attempt a second admitted Rust workload while the first owns the machine lease.", "Queue the second workload; active Rust lease intervals never overlap, and independent work is not globally blocked.", "OS process ancestry and actual owner intervals; Cargo child workers are not extra lease owners."),
"E02": ("T4", "journey", "Hold A, queue B, run independent C, reconnect to B, then release A.", "Submit another request that would overwrite B's queue record.", "B retains its identity and executes exactly once; duplicate/overlap behavior follows the explicit contract.", "Returned job ID observed from queue through terminal state plus independent work counters."),
"E03": ("T4", "journey", "Hold a running prebuilt test while another repository's Rust producer starts.", "Make the held test attempt hidden compilation.", "Refuse the hidden compiler without lending the test a compile lease or blocking unrelated work.", "Test start/finish spans, independent producer progress and actual child compiler refusal."),
"E04": ("T4", "journey", "Start two independent ready checks with sufficient measured capacity and a third dependent check after its prerequisite.", "Request a CPU share outside the valid host-policy bound.", "Reject the invalid resource request before work; valid independent checks still overlap.", "Monotonic process spans, configured policy and actual admission/resource evidence."),
"E05": ("T4", "journey", "Use one original request deadline across setup, queue, execution and reconnect.", "Exhaust the request budget in the queue before the producer becomes eligible.", "The expired producer never starts; reconnect does not renew the deadline and terminal timeout retains its cause.", "Original monotonic start, remaining-budget transitions, process ledger and terminal record."),
"F01": ("T4", "journey", "Query and use a busy but live service, then recover after independently verified owner death.", "Corrupt its readable marker while the real owner still holds its lock.", "Do not steal the live lock; identify the corrupt record, then permit ordinary recovery after owner death.", "Actual lock/boot/process identity, successful next request and record-specific diagnostics."),
"F02": ("T4", "journey", "Continuously resolve one returned job ID through queue, start and terminal transition.", "Hold an actual Windows reader open across atomic state replacement.", "Readers never observe an unknown interval; replacement completes or yields explicit failure, and success is published only after owner release.", "Synchronized actual file reader/writer and returned-ID observations, not a delay-based race guess."),
"F03": ("T4", "journey", "Cancel an owned process tree and submit a normal successor to the same resource.", "Interrupt the owner at a controlled point before terminal-result persistence.", "No stranded ownership or surviving owned child; successor progresses and cancellation/failure remains explicit.", "Real OS identities, process exits, locks, durable result and successor output."),
"F04": ("T4", "host", "Run normal/failed/cancelled native work while observing children and an unrelated protected data directory.", "Launch a descendant through an alternate shell outside the intended containment group.", "Detect/contain the escaping child and preserve unrelated data; interactive Windows additionally observes no unwanted console.", "Native process-group/job-object evidence and interactive window observer where required; headless CI is insufficient for the window claim."),
"G01": ("T2", "journey", "Run actual clippy, doctest and response-file compiler forms from a nested manifest root.", "Change one response-file argument to request a prohibited compile/profile.", "Refuse the intended prohibited invocation while preserving legitimate long-command and doctest behavior.", "Actual resolved tool/argv, response-file bytes, compiler work and named diagnostics."),
"G02": ("T2", "journey", "Run a named real required test for each selected language and propagate its successful observation.", "Select zero tests while retaining a process exit of zero.", "The required outcome is missing and all consumers refuse success; JSON parsing cannot substitute for a product test.", "Expected named test observations/counts from actual test execution and stored/admission readers."),
"G03": ("T7", "journey", "Validate lib/bin/test/example/bench targets with equivalent separate and proposed consolidated lint routes.", "Plant one named lint in an example target omitted by the consolidated route.", "The equivalence check fails and the necessary separate invocation remains required.", "Real diagnostic code/location and required final product comparison across the two routes."),
"H01": ("T6", "journey", "Pass a real cold then warm compile result to the shipped artifact consumer.", "Substitute a preflight-only result for the required compile result.", "Consumer refuses insufficient stage; valid real build-to-compile aliasing remains accepted.", "Actual stored reply, stage, source, resolved file and independent digest through the real reader."),
"H02": ("T6", "journey", "Create valid package bytes and passing required output-free test outcomes for the selected source.", "Fail one required output-free test while leaving the package bytes unchanged.", "Stored, consumer and publication admission all refuse; intact archive bytes do not override the failed outcome.", "Independently verified archive digest plus exact required outcome IDs/statuses and each admission result."),
"H03": ("T6", "journey", "Resolve the exact produced artifact cold and warm, bound to source/workspace/producer/stage/path/digest.", "Alter the artifact bytes while preserving file size and modification time.", "Read-only admission refuses the changed digest and performs no rebuild or repack.", "Independent SHA-256 and resolved-path/source identity plus zero producer starts during admission."),
"H04": ("T6", "journey", "Retrieve one valid workspace's artifact with its exact scope and digest.", "Supply the same otherwise-valid workspace selector twice.", "Return usage/refusal with no usable widened result; one valid selector remains accepted.", "CLI exit, exact returned identity set, actual bytes and independent process counter."),
"H05": ("T9", "journey", "Admit producers, package/sign them, run installed-package QA, then admit the exact final artifact for a dry-run provider upload.", "Remove required installed-package QA from the otherwise valid publication evidence.", "Publication refuses before upload; packaging is not circularly blocked on tests that need the package.", "Stage DAG and explicit transformation hashes through actual public/private provider adapters with sending disabled."),
"I01": ("T8", "hosted", "Run all four routes and dispatch the exact public candidate only when each route's prerequisites pass.", "Add a push trigger to a workflow required to be explicit-dispatch-only.", "Preflight rejects the unexpected activation route before local work or dispatch.", "Generated workflow semantics, real route process/QA ledgers and actual GitHub request identities."),
"I02": ("T8", "hosted", "Wait for the matching repository/workflow/head/run/attempt and all required native jobs to finish successfully.", "Return an unrelated green run while the bound run remains queued or failed.", "Withhold success and do not dispatch a duplicate when reconnecting.", "Actual hosted run/attempt/source identity, required job results and dispatch count."),
"I03": ("T8", "journey", "Generate and execute one final platform plan, including the planner's own required qualification path.", "Change one semantic target/profile flag between the plan and actual command.", "Report the exact command difference and reject the proof; an empty self-selected run cannot pass.", "Independently captured actual argv and required report/unit inventory compared to the declared plan."),
"I04": ("T10", "hosted", "Qualify the exact original package and per-platform engine bytes on every shipped platform before recommending installation.", "Repack the archive after its native qualification while keeping the old report.", "Publication/install recommendation is refused for the changed bytes or missing platform evidence.", "Original archive hashes, unpacked file hashes and actual platform/run identities, including Linux if shipped."),
"J01": ("T5", "journey", "Observe progress from the real public entry while a post-preflight command is held, then let it fail with a known reason.", "Drop the terminal reason in the launcher while retaining its nonzero exit.", "The diagnostic acceptance assertion fails; required step/exit/reason/log fields must survive in CLI and parseable JSON.", "Read progress before completion and independent stderr/exit evidence without issuing a second request."),
"J02": ("T5", "journey", "Record overlapping preflight, queue, compile, test and finalization spans using a monotonic clock.", "Delete one recorded wait span from the report.", "Reconciliation exposes uncovered time instead of attributing it to compilation or adding overlapping durations.", "Independent interval-union calculation, wall clock, actual process ancestry and explicit uncovered interval."),
}

ANNEX_MAP = {
"LR2-1":(["A01","A02"],"documentary","Taking over without the current contract is a documented execution failure, not a property a binary can prove."),
"LR2-2":(["A06","H02"],"revised","Require complete selected outcomes; preserve valid independent evidence rather than restoring the retired whole-batch cache rule."),
"LR2-3":(["D01","A06","E05"],"revised","Bind immutable source and bound expensive work; moving main alone does not invalidate a correctly pinned candidate."),
"LR2-4":(["E04","J02"],"runtime","Observe ready-work overlap and time attribution; no new arbitrary CPU-percentage target."),
"LR2-5":(["D02","D05","J02"],"revised","Retain warm reuse and actual-work measurement; historical batch sizes are not today's contract."),
"LR2-6":(["A01"],"documentary","Apply latest settled cache requirement without asking the owner to decide a routine implementation detail."),
"LR2-7":(["A01","A02","H02"],"revised","Preserve complete outcome admission; do not reintroduce the old false per-crate-pass mechanism."),
"LR2-8":(["A05","D06","J02"],"documentary","One counter cannot establish cache failure; use actual cache bytes/units and scope the claim."),
"LR2-9":(["A01","A06"],"documentary","Respect the latest selected scope; no gate runtime rule for an agent's proposal."),
"LR2-10":(["A01","A06","D05"],"documentary","Feature-compatible sharing is measured, but changing approved grouping is a separate owner-decision matter."),
"LR2-11":(["B01","I04"],"revised","One exact qualified distribution identity replaces manual host pin edits; historical reviewer names are not enforced."),
"LR2-12":(["A02","A06"],"documentary","Persist failure-to-assertion traceability; the tracker makes missing evidence visible, not human memory automatic."),
"LR2-13":(["A05","A08"],"documentary","Retain correct source/host provenance."),
"LR10-1":(["B01","H01","I04"],"runtime","Exercise the production packaged path, not only a checkout binary."),
"LR10-2":(["I04","B01"],"runtime","Require packaged entry/files and native results for the same bytes."),
"LR10-3":(["D01"],"runtime","Explicit variant: committed Git executable modes must not be reconstructed from Windows host permissions."),
"LR10-4":(["F01","F03"],"runtime","A failed process listing must not permanently pause admission; actual owner state controls safe recovery."),
"LR10-5":(["B03","C07","G01"],"revised","Apply target/capability-specific lint requirements; do not require every foreign-platform tool on each host."),
"LR10-6":(["C02","A06","G01","H05"],"runtime","Resolve cheap prerequisites together; preserve target flags, actual packaging route and diagnostics."),
"LR10-7":(["A01","A02"],"documentary","Do not revive a retired mechanism just because it appeared in the historical source."),
"LR10-8":(["B01","I04"],"runtime","Compare the actual qualified engine identity on each selected platform."),
"LR10-9":(["B01","B06"],"revised","Retire competing executor paths after parity proof; compatibility aliases cannot retain a second gate."),
"LR12-err1":(["C02","A02"],"revised","Check applicable citation targets without restoring retired commit-text or skip-CI policies."),
"LR12-err2":(["A05","H05"],"documentary","Source/publication inspection is separate from gate runtime behavior; do not auto-publish private evidence."),
"LR12-err3":(["F01","F03"],"runtime","Recovery must handle the real busy/paused state, not only an idle broker."),
"LR16.3-b1":(["C02","B01","H05"],"runtime","Full path rehearsal includes native helpers, host resources and provider admission."),
"LR16.3-b2":(["A05","I04"],"evidence","A staged candidate remains unqualified until its actual required witnesses exist."),
"LR16.3-b3":(["A05","I01","H05"],"evidence","Inspect every relevant activation/upload path before claiming it cannot run."),
"LR16.3-b4":(["I01","H05","I04"],"runtime","Unqualified scheduled publication must be structurally refused; cancelling one run is not proof of prevention."),
"LR17A-1":(["A06","D01","E05"],"revised","Bound work and required result completeness; retain independent valid outcomes instead of restoring historical batch invalidation."),
"LR17A-2":(["A02","A06"],"documentary","All findings link to an applicable current condition; existence of an audit does not prove execution."),
"LR17A-3":(["F01","F03","D01","B01"],"runtime","Distinguish process health, admission-open state, valid source identity and an actual successful successor."),
"LR17A-4":(["A05","D02","D05","I04"],"evidence","Separate staged/checkout/installed identities and scopes; no old receipt protocol is restored."),
"LR17A-5":(["A04","D01","C06","H03","I04"],"runtime","Assertions use actual production roots/IDs and exact candidate evidence; predictions alone are not proof."),
"LR17A-6":(["B03","C04","D03"],"runtime","Cover equivalent native-manifest syntax through every consumer; retain actual parser semantics."),
"LR17A-7":(["A01","A04","D03","H02"],"revised","Require exact compiler identity and intended refusal cause; a legitimate cache miss can recompute."),
"LR17A-8":(["A03","A06"],"documentary","Retain assertions until demonstrably replaced; more review prose is not execution."),
"LR17A-9":(["A03","A05","B06"],"revised","Actual process/capability enforcement replaces a fragile command-text hook; disclosure of a bypass is documentary."),
"LR17A-10":(["A05","A06","I04"],"documentary","Retrieve actual missing proof instead of making the owner fetch existing evidence."),
"LR17B-1":(["D02","D07","E04","J02"],"documentary","Timing/reuse claims require host-scoped observations; historical performance demands are not benchmark thresholds."),
"LR17B-2":(["A01","A06","A07"],"documentary","Preserve product/host scope and qualify the gate independently of an unready named product."),
"LR17B-3":(["A01","A05","A06","A08"],"documentary","Keep pass/fail/unmeasured states separate and continue authorized work."),
"LR17B-4":(["A01","A05","C02"],"documentary","A question is not a decision; report concrete impact from source and execution evidence."),
"LR17B-5":(["A01","A03","A06"],"documentary","Use current authority and complete-candidate review; do not enforce historic reviewer names in runtime."),
"LR17B-6":(["A06"],"documentary","Execution and recovery remain assigned work; a gate binary cannot prove an agent completed it."),
"LR17B-7":(["A03","A05","B06"],"documentary","Keep disclosed safeguard failure separate from actual process enforcement evidence."),
"LR17B-8":(["A02","A06"],"documentary","Preserve one concrete case/proof/remaining-work inventory with dated changes."),
"LR19N-1":(["D02","D03","F01","G01"],"runtime","Incidental labels are not build inputs; identity queries are not compiler workload and observation errors remain scoped."),
"LR19N-2":(["D02","D04","H02","I04"],"revised","Explicit equal-count outcome-ID substitution must fail; old blanket missing-cache refusal is not reinstated."),
"LR19N-3":(["D02","D04","H02"],"superseded_mechanism","Retire blanket refusal of ordinary legitimate cache misses. Retain exact outcome identities, supported invalidation and no unexplained unrelated work."),
"LR19N-4":(["D01","E05","F02","F03","I04"],"runtime","Synchronized replacement and process cleanup failures stay failed even if a later attempt passes."),
"LR19N-5":(["A01","A06","I04"],"documentary","Carry authorized packaging and actual-pair proof to completion without repeating completed steps."),
"LR19N-6":(["D02","D04","I04"],"revised","A forecast matching unnecessary work is still a failure of minimal invalidation; legitimate misses may rebuild."),
"S7.4-1":(["A01","A02"],"documentary","Retain the current reviewed matrix as input; a binary cannot certify an agent read it."),
"S7.4-2":(["A05"],"documentary","Only claim a file exists after checking its actual saved bytes/path."),
"S7.4-3":(["A02","A06"],"documentary","Use executable assertions and a concrete failing cause instead of repeated wording reviews."),
"S7.4-4":(["H05","I04"],"revised","Correct packaging-before-installed-QA-before-publication dependency, not an impossible admission cycle."),
"S7.4-5":(["C01","E03","I01"],"runtime","Preflight runs without acquiring or waiting for the Rust compile lane."),
"S7.4-6":(["A02","A04"],"documentary","Expected outcomes come from the agreed contract, independently of current implementation convenience."),
"S7.4-7":(["A01","A06"],"documentary","Use latest authorized scope; do not reinstate the historical eight-step freeze as a new global blocker."),
"S7.4-8":(["A01","A06","J01"],"documentary","Use the observed error and available instructions to perform routine next steps."),
"S7.4-9":(["A02","A03","A05"],"documentary","Claims of review require the actual reviewed source/requirements; historic named reviewers are not runtime policy."),
"S7.4-10":(["A04","D01"],"runtime","Controlled edits use a pinned valid fixture and independent expected affected sets, not arbitrary changing product commits."),
"S7.4-11":(["A04","A05","J01"],"evidence","An old table is retained as history and cannot diagnose the selected current run."),
"S7.4-12":(["A04","A05","A06"],"evidence","Count actual independently specified controls and their measured scope; missing controls remain uncovered."),
"S7.4-13":(["A02","A05"],"documentary","Retain complete source provenance and disclose incomplete source scope."),
"S7.4-14":(["A02","A05"],"documentary","Preserve verbatim source vs interpretation and audit the inventory itself."),
"S12.4-1":(["D01","C02","H05"],"revised","Immutable publication source and prerequisites remain; retired metadata/commit-format rules are not revived."),
"S12.4-2":(["B05","H01"],"runtime","Real entry/consumer compatibility must propagate successful preflight correctly."),
"S12.4-3":(["A01","A05"],"documentary","Ask only genuinely unresolved owner decisions with context; no runtime approval gate."),
"S12.4-4":(["C07","H05"],"revised","Provider/platform capability controls publication; do not require a particular physical Mac or Dell."),
"S12.4-5":(["B01","C04"],"superseded_mechanism","Retired privileged trust-refresh and stale host repository registry must not be resurrected; current identity/provider rules still apply."),
"S12.4-6":(["A06","C07","E03"],"documentary","Do not block independent authorized work on a physical machine or unrelated publication."),
"S12.4-7":(["B05","C02","H05"],"runtime","Use real Windows path/archive invocation; a drive colon must not be interpreted as a remote tar host."),
"S12.4-8":(["D08","F03","I04"],"runtime","Explicit actual packaged-helper cleanup and Windows replacement witness, not only generic child cleanup."),
"S12.4-9":(["C02","A02"],"documentary","Apply current repository-required metadata checks only; historical PR format is not a new gate kernel rule."),
"S12.4-10":(["A05","G02","H05"],"revised","Actual required journey and installed-artifact semantics supersede remembered retired QA adapter names."),
}

ANNEX_TITLES = {
"LR2-1":"Takeover ignored the reset plan and decision history",
"LR2-2":"Known red cases invalidated a long batch",
"LR2-3":"A superseded candidate consumed five hours",
"LR2-4":"Idle capacity and serialization went unobserved",
"LR2-5":"Another cold serial batch repeated the waste",
"LR2-6":"A settled cache rule was returned to the owner",
"LR2-7":"A previously removed false-pass mechanism was proposed again",
"LR2-8":"One counter was misreported as a broken cache",
"LR2-9":"Closed grouping work was reopened",
"LR2-10":"Feature alignment reopened the same grouping decision",
"LR2-11":"Manual pin churn skipped applicable review",
"LR2-12":"Findings and decisions remained only in chat",
"LR2-13":"Source messages were attributed to the wrong host",
"LR10-1":"Checkout success was reported as installed success",
"LR10-2":"Published packages lacked native proof and required files",
"LR10-3":"Windows file modes produced the wrong snapshot tree",
"LR10-4":"A failed process listing stranded broker admission",
"LR10-5":"Foreign-platform lint rejected bundled helpers",
"LR10-6":"Six runs discovered one prerequisite failure each",
"LR10-7":"New changes contradicted the already agreed plan",
"LR10-8":"Mac and Dell consumed different engine versions",
"LR10-9":"Two competing compile paths remained active",
"LR12-err1":"Contract citations named a nonexistent heading",
"LR12-err2":"Public-branch safety was asserted without inspection",
"LR12-err3":"Recovery worked only when the broker was already idle",
"LR16.3-b1":"Four release attempts first exercised four missing seams",
"LR16.3-b2":"Staged and proven states needed explicit separation",
"LR16.3-b3":"Upload behavior was inferred from only one path",
"LR16.3-b4":"Scheduled publication nearly shipped untested code",
"LR17A-1":"Long already-invalid batches continued consuming work",
"LR17A-2":"An exhaustive audit did not constrain the actual changes",
"LR17A-3":"Healthy process state concealed paused admission",
"LR17A-4":"Candidate, checkout and installed results were conflated",
"LR17A-5":"Predictions used the wrong paths, identity or candidate",
"LR17A-6":"Manifest spellings broke inconsistent hand-written readers",
"LR17A-7":"Wrong-cause assertions and unproven compiler changes passed review",
"LR17A-8":"Each review finding became another isolated task",
"LR17A-9":"A command-text safeguard was bypassed and not disclosed",
"LR17A-10":"Existing proof was ignored while choosing the next repair",
"LR17B-1":"Timing and reuse claims lacked measured host evidence",
"LR17B-2":"Product scope and the complete execution path were lost",
"LR17B-3":"Partial results repeatedly stopped authorized execution",
"LR17B-4":"A question and an impact claim were misinterpreted",
"LR17B-5":"The owner had to repeat settled decisions and review scope",
"LR17B-6":"The fix-one-review-one loop was repeated",
"LR17B-7":"The owner had to uncover a quietly bypassed safeguard",
"LR17B-8":"Handoffs lost the agreed executable sequence",
"LR19N-1":"Request labels invalidated cache keys and probes were misclassified",
"LR19N-2":"Outcome identity swaps required more than equal counts",
"LR19N-3":"Historical blanket miss-refusal conflicted with valid recomputation",
"LR19N-4":"Cleanup and Windows replacement failed during an installed probe",
"LR19N-5":"Completed steps were repeated instead of finishing delivery",
"LR19N-6":"A matching forecast still authorized unrelated recompilation",
"S7.4-1":"Acceptance takeover ignored the existing plan and matrix",
"S7.4-2":"A file was claimed saved before it existed",
"S7.4-3":"Repeated review replaced diagnosis of the failing test",
"S7.4-4":"Release admission depended on an impossible test",
"S7.4-5":"Compile-free checks were put through the broker",
"S7.4-6":"Requirements were rewritten to match current code",
"S7.4-7":"Work expanded outside the agreed current scope",
"S7.4-8":"The owner was asked to solve an explained invocation error",
"S7.4-9":"A proposal was asserted checked without the required reading",
"S7.4-10":"Controlled fixtures were replaced with arbitrary product commits",
"S7.4-11":"A stale table was reported as a current failure",
"S7.4-12":"Incomplete expected-case lists were reported as complete",
"S7.4-13":"Required source transcripts were omitted",
"S7.4-14":"Paraphrases and missing incidents distorted the review",
"S12.4-1":"Publication source and metadata changed under active runs",
"S12.4-2":"A gate upgrade broke successful preflight consumers",
"S12.4-3":"Settled questions were reopened without context",
"S12.4-4":"Publishing remained tied to the wrong physical machine",
"S12.4-5":"A retired privileged trust-refresh blocked an app",
"S12.4-6":"An unrelated pack blocked independent authorized delivery",
"S12.4-7":"Git Bash tar treated a Windows drive as a remote host",
"S12.4-8":"The packaged helper escaped cleanup and blocked promotion",
"S12.4-9":"Pull requests missed applicable repository metadata",
"S12.4-10":"QA instructions described the wrong journey and installed contract",
}

def case(case_id, gid, polarity, family, kind, title, action, expected, oracle, *, platforms=None, record_ids=None):
    return {"id":case_id,"group_id":gid,"family_id":family,"polarity":polarity,
            "title":title,"setup":"Start from the same verified valid fixture/state as its paired control; reuse warm state where the transition permits.",
            "action":action,"expected":expected,"oracle":oracle,
            "expected_refusal":expected if polarity=="negative" else None,
            "negative_rule":"A negative test passes only if its intended safe response is observed. An unrelated error, zero selected assertions or missing prerequisite is not a pass." if polarity=="negative" else None,
            "platforms":platforms or (["documentary"] if kind=="documentary" else ["windows","macos","linux"]),
            "execution_kind":kind,"record_ids":record_ids or [],
            "implementation":{"status":"unbound","test_ids":[],"source_paths":[],"binding_scope":"No implementation claim; root must bind a reviewed executable assertion, not merely a test name."},
            "evidence_status":"not_run","runtime_qualification":False}

cases=[];groups=[]
for original in MAIN['invariant_groups']:
    gid=original['id'];family,kind,pos,neg,expected,oracle=PAIRS[gid]
    p=case('G-'+gid+'-P',gid,'positive',family,kind,original['title']+' — valid control',pos,'The valid request completes with the explicitly required observations; documentary/evidence controls establish only their stated scope.',oracle)
    n=case('G-'+gid+'-N',gid,'negative',family,kind,original['title']+' — single-fault control',neg,expected,oracle)
    p['paired_case_id']=n['id'];n['paired_case_id']=p['id']
    cases += [p,n]
    groups.append({"id":gid,"title":original['title'],"domain":original['domain'],"family_id":family,"kind":kind,
                   "record_ids":list(original['observation_ids']),"positive_case_ids":[p['id']],"negative_case_ids":[n['id']],
                   "oracle":oracle,"required_platforms":p['platforms'],"source_group":original,
                   "coverage_status":"designed_unbound","qualification_status":"not_run"})

# Additional variants are distinct assertions, not 53 fresh fixtures. They run
# as dependent phases of their family journey after one valid baseline.
VARIANTS = [
("git-modes","D01","T1",["LR10-3"],"windows","Commit a file-mode change and select that exact Git tree on Windows.","Reconstruct the selected tree using host executable permissions instead of committed modes.","Reject the wrong tree identity; the committed Git-mode control passes.","Compare Git object/tree IDs and index modes, not Windows filesystem mode bits."),
("admission-after-observation-error","F01","T4",["LR10-4","LR17A-3"],"all","Restore process observation after one temporary observation failure and submit ordinary work.","Fail the process-listing operation while a verified owner remains live.","Do not steal ownership; after observation/owner recovery admission reopens and a real successor succeeds.","Real lock/process identity plus actual successor product, not a health string alone."),
("outcome-identity-swap","H02","T6",["LR19N-2","L188"],"all","Admit exactly four named required passing outcomes.","Keep the count at four but replace one required outcome ID with an unrelated passing ID.","Refuse for the missing required identity even though the count is unchanged.","Set equality of required and successful compatible outcome IDs, not counts alone."),
("legitimate-cache-miss","D02","T3",["LR19N-3","LR19N-6","L94"],"all","Change one declared input and rebuild only its affected producers.","Restore a retired blanket cache-miss refusal for that legitimate changed input.","The legitimate request must complete by recomputing; blanket refusal fails acceptance.","Known edit-to-dependency set, actual producer starts and output bytes."),
("packaged-helper-cleanup","F03","T4",["S12.4-8","L151"],"all","Run the actual packaged entry, shut down its owned helper, and replace its candidate directory.","Keep a real helper process or file handle alive in that candidate directory.","Cleanup/replacement acceptance fails and identifies the owned surviving process/handle.","Actual child identity and filesystem replacement; a generic test-helper ledger is insufficient."),
("preflight-no-compiler","C01","T1",["L7","L105","S7.4-5"],"all","Complete all static checks with installed prerequisites without requesting producer authority.","Make an app preflight command spawn go vet or another real compiler.","Refuse compiler work before it produces output; go vet is QA, not compile-free preflight.","Observe actual compiler/installer children; version queries are identity probes, not workload."),
("preflight-all-static-errors","C02","T1",["L6","L105","L158"],"all","Verify each independent static prerequisite individually in the valid fixture.","Remove two independently checked required prerequisites in one request.","Report both distinct failures in the first preflight and start no producer.","Expected set of independently seeded errors, not merely nonzero exit."),
("ci-only-cold","I01","T8",["L174","L198"],"all","Run ci-only with valid preflight and dispatch eligibility on cold local state.","Start a local producer or Go QA command before dispatch.","The zero-local-work assertion fails even if hosted CI eventually passes.","Independent local producer/Go/compiler/broker and GitHub request counters."),
("ci-only-warm","I01","T8",["L174","L198"],"all","Run ci-only after a successful local build has warmed all reusable state.","Revalidate a local required Go QA outcome before dispatch.","Refuse the route implementation's extra local QA; warmth does not authorize it.","Actual process/QA ledger, not only zero Rust compiler calls."),
("ci-only-busy-lane","I01","T8",["L66","L74","L198"],"all","Hold the Rust compile lease in another home and dispatch ci-only after preflight.","Wait for that unrelated compile lease before dispatching.","The dispatcher must make progress independently; an unnecessary lease wait fails.","Synchronized held lease, preflight and real dispatch event without timing-ratio assumptions."),
("ci-local-failure","I01","T8",["L161","L174"],"all","For ci, verify remote startability before work and dispatch after successful required local outcomes.","Fail a required local output-free test after successful preflight.","Do not dispatch ci; preserve the local failed outcome and reason.","Exact local outcome and GitHub dispatch count zero."),
("private-ci-refusal","I01","T8",["L80","L198"],"all","Use the explicitly permitted local route for a private app.","Request hosted dispatch for the private app under the unchanged no-private-hosted policy.","Refuse before remote dispatch; no invented approval or silent public fallback.","Verified repository visibility, current policy and actual remote request absence."),
("frontend-only-rust-unchanged","D04","T3",["L118","L137","L157"],"all","Warm a Rust plus independent frontend product and edit only frontend source.","Recompile unchanged Rust units for the independent frontend edit.","The negative assertion fails on any avoidable Rust compile; frontend outputs must still update.","Real Cargo/compiler events and changed frontend bytes, not gate-reported hit alone."),
("embedded-frontend-rust-changes","C04","T3",["L137","L157"],"all","Build a Rust product that actually embeds a generated frontend asset.","Change the embedded asset but reuse the old affected Rust output.","Rebuild the affected Rust dependency closure and observe the new embedded bytes.","Run the resulting binary and read embedded content; unrelated Rust workspace stays unchanged."),
("go-only-build-store","B03","T2",["L159","L178","L201"],"all","Build, store and execute a real Go product through a Go-only generated plan.","Return successful Go QA but omit the required Go executable product.","Product admission refuses missing executable even though go test passed; Cargo is not required.","Independent execution/hash of the stored Go binary plus expected named QA observation."),
("go-only-test-failure","G02","T2",["L201","L188"],"all","Run a Go-only module with one named required passing test.","Make only that Go test fail while all product bytes remain valid.","CLI, stored result and publication admission fail with the test identity and reason.","Actual Go test event, exit and downstream admission results."),
("same-size-tamper","H03","T6",["L118","L176","L208"],"all","Retrieve the exact intact product through read-only stored admission.","Change one product byte and restore its size and modification timestamp.","Refuse the digest mismatch without compiling or repacking.","Independent hash plus no producer-side effects during admission."),
("selector-unknown","H04","T6",["L82","L103","L204"],"all","Read the known single workspace after its successful build.","Replace only the selector value with an unknown workspace.","Return specific selection refusal and no full-scope artifact fallback.","Exact returned scope, exit and artifact absence."),
("selector-blank","H04","T6",["L82","L204"],"all","Read one known workspace with a nonblank selector.","Pass a blank selector value.","Return usage/refusal without treating blank as all workspaces.","Actual argv, nonzero usage outcome and zero usable result."),
("cancelled-output-free","H02","T6",["L98","L188"],"all","Admit intact artifacts with all required compatible output-free tests passed.","Change one required test outcome to cancelled while keeping its prior pass and product bytes.","All relevant admission readers refuse until valid revalidation passes.","Newest compatible outcome status and each consumer result."),
("missing-output-free","H02","T6",["L188","LR19N-2"],"all","Admit all exact required output-free outcomes.","Remove one required outcome record while leaving the archive intact.","Refuse missing evidence; archive existence cannot substitute for the test.","Exact required-outcome set and independently unchanged artifact hash."),
("skipped-output-free","H02","T6",["L48","L188"],"all","Execute the named required test and observe success.","Mark the required test skipped while preserving exit zero.","Treat the required behavior as unmeasured and refuse success.","Real selected named-test observation and required outcome terminal state."),
("pending-output-free","H02","T6",["L113","L188"],"all","Complete and admit one required output-free test after it releases its owner.","Leave revalidation running while a previous pass remains stored.","Refuse publication pending the current required result; prior pass cannot mask active revalidation.","Live request identity, owner state and admission status."),
("stale-output-free","H02","T6",["L53","L188"],"all","Use passing required outcomes bound to the selected source and effective inputs.","Substitute a passing test result from an older incompatible source.","Refuse stale outcome identity despite unchanged package bytes.","Source/input digests and exact required outcome identity."),
("packaging-installed-publication","H05","T9",["L29","L47","L188","S7.4-4"],"all","Admit producers, create package, exercise that installed package, then admit final publication.","Require installed-package QA before the package-producing step is allowed to run.","Reject the dependency cycle; publication still requires installed QA after packaging.","Executable acyclic stage graph and exact transformation/artifact hashes."),
("private-provider-handoff","H05","T9",["L46"],"all","Dry-run the existing private provider using authentic admitted artifact bytes and no external upload.","Select an unsupported provider for the same artifact.","Refuse at provider admission before network upload or rebuild.","Actual private provider adapter path, final byte hash and send-disabled transport observation."),
("progress-before-terminal","J01","T5",["L202","L213"],"all","Hold a real post-preflight command and read its public progress before allowing completion.","Buffer all progress until process exit.","Fail the live-progress assertion even if the eventual terminal result is correct.","Observed timestamps/messages while the owned process is still running."),
("formatted-compile-error","J01","T5",["L57","L212","L213"],"all","Compile a formatted valid Rust fixture through successful preflight.","Introduce a formatting-valid type error in the same source.","Reach the actual compiler and retain its step, exit, diagnostic and log reference in CLI/JSON.","Actual compiler invocation and expected diagnostic; formatting refusal is the wrong negative cause."),
("owner-release-before-success","F02","T4",["L113"],"all","Observe terminal success only after the request relinquishes its compile owner.","Publish success while the owner lock remains held.","Fail the ordering assertion even though the compiled output is valid.","Synchronized real owner release and externally visible terminal result."),
("queue-created-before-id","F02","T4",["L115","L179"],"all","Return a job ID whose queued record is immediately resolvable.","Pause persistence before the record exists but expose the job ID.","Fail the no-unknown-interval assertion; every returned ID must resolve.","Repeated public ID lookup synchronized with actual creation boundary."),
("pid-and-boot-reuse","F03","T4",["L117","L148"],"all","Cancel a verified owned process and allow a successor request.","Present an unrelated process with a stale PID/boot/group identity from an old owner record.","Never signal the unrelated process; stale ownership is reclaimed safely or refused with a precise cause.","Actual OS identities and unrelated sentinel process survival; targeted isolated fault injection is justified."),
("trim-cancellation","D08","T4",["L195","L203"],"all","Wait for trim ownership, release it and run the waiting request normally.","Cancel the waiting request before trim ownership is available.","Remove only the cancelled wait; no stranded lock or blocked successor.","Real trim lock, waiting request state and successful ordinary successor."),
("windows-long-response-file","G01","T2",["L153"],"windows","Compile a real wide dependency/argument fixture using the platform's response-file path.","Hide a prohibited flag in that response file.","Refuse that flag while the otherwise-identical long valid invocation succeeds.","Actual long invocation/response bytes and native compiler observations; short mocked argv is insufficient."),
("windows-console","F04","T4",["L85"],"windows-interactive","Run the packaged background launcher under an interactive window-event observer.","Enable a child creation path that creates a visible console window.","Detect the unexpected window without mistaking a failed/no-op workload for success.","Interactive desktop observer plus successful owned workload and exact child identity."),
("installer-preflight-refusal","C05","T7",["L150","L193"],"all","Preflight reports a missing tool pin without installing it.","Start an installer automatically during preflight or a warm reuse query.","Fail the side-effect assertion and show zero admitted installer starts.","Independent real installer start counter and no change to installed pin bytes."),
("repo-build-no-deploy","B06","T2",[],"all","Build a web product to owned artifacts using a pure producer.","Add a deployment/service-restart/cache-purge effect to its ordinary build command.","Reject unauthorized production effects before execution; explicit downstream deploy consumes admitted bytes.","Sandboxed effect observer and real generated product; no real production side effects are permitted in the test."),
("native-missing-command","C02","T1",["L158","L192"],"all","Resolve the build and packaging entrypoints required by a selected Cargo/Go/Node product in the current fourteen-repository delivery.","Reference one nonexistent required script such as a removed release helper.","Preflight names the missing entrypoint before native compile; omitted unsupported products remain explicitly unqualified.","Tracked file/script existence and exact generated command binding for the selected product and its native helper dependencies."),
("required-database-journey","G02","T2",[],"all","Run the application's required database-backed journey against an isolated test database.","Remove the database and let the test self-skip.","Required application acceptance remains blocked/unmeasured, never green from skip.","Named journey observations and isolated service identity; no production database use."),
("discovery-active-under-probes","B02","T8",[],"all","Discover a selected Cargo, Go or Node product whose actual manifest consumes source or a runtime under a probes directory.","Exclude that dependency solely because its directory is named probes.","Reject the incomplete selected-product graph; historical probes remain excluded unless actually consumed. This control does not qualify SwiftRight's deferred Swift SDK.","Known in-scope manifest dependency edge and complete selected-product input closure, including required native helpers."),
("go-cgo-native-containment","B06","T7",["L139","L201"],"all","Run a valid Go/cgo QA case under its allowed native capability and shared Go cache.","Make a test child launch an unauthorized Rust compiler through an indirect wrapper.","Refuse the Rust child even if the Go parent swallows the error; normal cgo work remains valid.","Actual native process ancestry/capability and named real Go test result."),
]

for slug,gid,family,rids,platform,pos,neg,expected,oracle in VARIANTS:
    kind='hosted' if gid in ('I01','I02','I04','D06') else ('host' if platform=='windows-interactive' else 'journey')
    platforms=['windows','macos','linux'] if platform=='all' else [platform]
    p=case('V-'+slug+'-P',gid,'positive',family,kind,slug.replace('-',' ')+' — valid control',pos,'Complete the stated valid control with the independent required observation.',oracle,platforms=platforms,record_ids=rids)
    n=case('V-'+slug+'-N',gid,'negative',family,kind,slug.replace('-',' ')+' — single fault',neg,expected,oracle,platforms=platforms,record_ids=rids)
    p['paired_case_id']=n['id'];n['paired_case_id']=p['id'];cases.extend([p,n])
    g=next(g for g in groups if g['id']==gid);g['positive_case_ids'].append(p['id']);g['negative_case_ids'].append(n['id'])

group_by_id={g['id']:g for g in groups}
records=[]
for o in MAIN['observations']:
    ids=[c['id'] for c in cases if c['group_id'] in o['invariant_group_ids'] and (c['id'].startswith('G-') or o['id'] in c['record_ids'])]
    explicit=[c['id'] for c in cases if o['id'] in c['record_ids']]
    outside=o['recommended_current_disposition']=='Outside'
    records.append({"id":o['id'],"namespace":"L","title":o['observation'],"original_text":o['archive_observation'],
                    "provenance":o['archive'],"disposition":o['recommended_current_disposition'],
                    "group_ids":o['invariant_group_ids'],"case_ids":ids,"explicit_variant_case_ids":explicit,
                    "coverage_status":"not_runtime_scoped" if outside else "designed_unbound",
                    "gate_runtime_obligation":not outside,
                    "review_note":("Outside the gate kernel's automated verdict. Related controls are shown for traceability; passing them does not establish that an agent/host/product obligation was fulfilled. " if outside else "Applicable controls are specified but not qualified. ")+o.get('recommendation_rationale',''),
                    "required_behavior":o['required_behavior'],"required_oracle":o['required_oracle'],
                    "remaining_proof":o['remaining_proof'],"historical_assertion_anchors":o['historical_assertion_anchors'],
                    "historical_status_is_not_current_evidence":True,
                    "historical_root_cause_status":"unresolved" if o['recommended_current_disposition']=='Unresolved' else "see_original_record",
                    "closure_policy":"Passing a current regression establishes only its stated prevention evidence; it does not retroactively explain an unresolved original incident or prove an outside-runtime obligation.",
                    "source_record":o})
for e in ANNEX['entries']:
    gids,disp,note=ANNEX_MAP[e['id']]
    ids=[c['id'] for c in cases if c['group_id'] in gids and (c['id'].startswith('G-') or e['id'] in c['record_ids'])]
    records.append({"id":e['id'],"namespace":e['namespace'],"title":ANNEX_TITLES[e['id']],
                    "original_text":e['row_text_verbatim'],"provenance":{"source_url":e['ssot_source_url'],"source_csv_url":e['source_csv_url'],"source_commit":e['source_commit'],"source_line":e['ssot_source_line'],"original_source_url":e['original_source_url']},
                    "disposition":disp,"group_ids":gids,"case_ids":ids,
                    "explicit_variant_case_ids":[c['id'] for c in cases if e['id'] in c['record_ids']],
                    "coverage_status":"designed_unbound" if disp in ('runtime','revised') else "not_runtime_scoped",
                    "gate_runtime_obligation":disp in ('runtime','revised'),"review_note":note,
                    "overlaps_numbered_inventory":True,"unique_incident_count_claim":False,
                    "historical_status_is_not_current_evidence":True,"source_record":e})
    for gid in gids: group_by_id[gid]['record_ids'].append(e['id'])

for c in cases:
    c['record_ids']=sorted(set(c['record_ids']+[r['id'] for r in records if c['id'] in r['case_ids']]))
    c['delivery_scope']={
        "adapter_selection": list(DELIVERY_SCOPE['adapters']),
        "repository_selection": list(DELIVERY_SCOPE['repository_ids']),
        "qualification_unit": "selected product and required dependencies",
        "scope_note": "Apply this behavior to the selected delivery. Historical wider examples do not require every audited repository or a deferred generic adapter before release.",
    }
    c['required_for_current_delivery']=True
    if c['id'].startswith('V-required-database-journey-'):
        # This inventory supplement came from the wider app audit. The generic
        # H02 required-outcome rule still applies to every selected product;
        # a separate database service is not automatically required by all 14.
        c['required_for_current_delivery']=False
        c['delivery_status']='deferred_reference_or_explicit_product_selection'
        c['delivery_scope']['scope_note']="Reference-only database-specific adoption case unless a selected product explicitly requires this isolated database journey. Required declared tests still must run; the generic missing/skipped-outcome controls remain current delivery requirements."

families=copy.deepcopy(MAIN['test_families'])
for family in families:
    family['source_required_oracle']=family['required_oracle']
    family['delivery_scope']={"adapters":list(DELIVERY_SCOPE['adapters']),"qualification_unit":"selected product and required dependencies"}
    if family['id']=='T1':
        family['required_oracle']="One real packaged entry on the exact selected source. Assert the four canonical routes, correct tool/parser identity, discovery of the selected Cargo/Go/Node products, actual pinned standard first, and zero producer/installer/dispatch work on red. Preserve required native helper dependencies. Explicitly refuse or report unsupported selected products as unqualified; do not require every deferred generic adapter or every audited repository."
    elif family['id']=='T2':
        family['required_oracle']="Reuse a small Rust + Node + Go/cgo fixture covering the selected Cargo, Go and Node product capabilities. Independently execute the selected products and check their required test observations. Noncompiling tests release Rust capacity without lending compiler authority. Include a real Node/web producer and no deployment effects in build. Generic Swift, Gradle, CMake, Python and custom adapters are deferred; that does not waive native helpers already required by the selected products or qualify unsupported SDK/mobile products."
    elif family['id']=='T8':
        family['required_oracle']="Generate the selected Cargo/Go/Node product graph twice, preserve its declared required actions and native helper dependencies, and compare exact rendered commands. Real ci-only proves no local work even while another home owns compilation, and waits for a bound live hosted conclusion with same-run reuse. Separate effectful deployment from build/test nodes. Verify adoption for the selected product; the full 53-repository inventory and former 30-active-repository set are not universal prerequisites."

supplements=copy.deepcopy(MAIN['supplemental_current_obligations'])
for supplement in supplements:
    supplement['source_supplement']=copy.deepcopy(supplement)
    if supplement['id']=='S01':
        supplement['title']='Deferred commerce/site adoption findings from the wider repository inventory'
        supplement['status']='reference_only_deferred_adoption'
        supplement['required_for_current_delivery']=False
        supplement['blocks_current_delivery']=False
        supplement['implementation_status']='deferred_adoption_reference; not a current gate release prerequisite'
        supplement['required_behavior']="When the referenced Damn, Rotten, RightSites, Stunning and Toxic products are explicitly adopted later, represent their actual producers and required tests, and separate build artifacts from deployment, restart, cache purge and upload. These repositories are outside the current fourteen-repository delivery. The same pure-build/no-unapproved-effects rule still applies to selected Cargo/Go/Node products today."
        supplement['positive_control']="For later adoption of the referenced commerce/site repositories, execute a pure producer and independently inspect its bytes before a separately selected deployment stage. This supplemental adoption exercise does not block the current selected delivery."
        supplement['delivery_scope_note']="Preserved as audited reference evidence. Do not require these repositories, their deployment migrations, or all 53 inventory repositories to pass before the selected gate/app delivery."

result={
 "schema":"rustright.acceptance-catalogue/1",
 "metadata":{
  "created":"2026-12-14","timezone":"Asia/Kolkata",
  "delivery_scope":DELIVERY_SCOPE,
  "source_archive_sha256":"8e75f74af1145c90a8b9458b32bbc3962d0024d5c117be3bd8cede950546c33d",
  "source_files":{n:hashlib.sha256((SOURCE/n).read_bytes()).hexdigest() for n in ('SSOT-215-Matrix.json','SSOT-Annex-77.json','Repository-Build-Matrix.json') if (SOURCE/n).is_file()},
  "numbered_observations":215,"annex_documentary_records":77,"total_record_rows":292,
  "record_count_warning":"292 documentary rows are not 292 distinct bugs. The 77 annex records overlap the 215 numbered observations; semantic links do not assert one-to-one deduplication.",
  "groups":len(groups),"cases":len(cases),"positive_cases":sum(c['polarity']=='positive' for c in cases),"negative_cases":sum(c['polarity']=='negative' for c in cases),
  "native_execution_claim":"This catalogue specifies tests. It contains no passing native runtime result. Bind an actual independently reviewed assertion and import exact-run evidence before claiming coverage or qualification.",
  "negative_test_semantics":"The test itself passes when the gate takes the specified safe response. Invalid requests normally must be refused; invalid cached state may instead require correct recomputation. Wrong-cause errors, missing prerequisites and zero selected tests never prove the intended negative case.",
  "journey_policy":"Use ten coverage families with dependent phases sharing warm fixtures. Reuse candidate executables and immutable caches across independent journeys. Fresh homes/hosts only where the behavior requires them; fault injection is reserved for otherwise unreproducible native boundaries.",
  "evidence_policy":"Candidate/source/test/fixture/manifest/platform/run/attempt and artifact identities must all match. Designed, source-bound, executed and passed are distinct. Missing/skipped/blocked observations remain unqualified. Manual notes cannot turn a test green.",
  "current_decision_corrections":[
   "Gate-specific RightKit launcher, generator and admission responsibilities move into one gate implementation; a locating compatibility alias is not a second engine.",
   "Four routes: preflight, compile, ci and ci-only. ci-only performs no local producer or Go QA work even on warm state.",
   "Preflight is compile-free and installer-free. go vet and compiler-backed manifest evaluation are not preflight operations.",
   "One shared compatible Cargo intermediate directory and one Rust compile owner do not mean shared private final outputs or abolition of genuine platform/feature boundaries.",
   "Packaging admission precedes packaging; installed-package QA follows packaging; publication admission requires final outcomes and hashes.",
   "The full gate/app delivery boundary does not impose a blanket all-repos prerequisite on independent approved Go QA or source work.",
   "Current delivery selects fourteen named Right-suite repositories and Cargo/Go/Node products; adoption is verified per selected product, not by declaring every product in a repository qualified.",
   "Generic Swift, Gradle, CMake, Python and custom adapters and unrelated commerce/site adoption are deferred; required native helpers of selected products and explicit unsupported-product refusal remain mandatory.",
   "Gate-related RightKit entry, generation and admission transfer is current work. Broad RightKit language migration follows the gate and selected real-app acceptance.",
   "No recurring Cargo-versus-gate speed benchmark or invented fixed wall-time threshold.",
   "Historical signed receipts, privileged trust refresh, named-machine publishing, blanket cache-miss refusal and retired review mechanisms are not reinstated."
  ],
  "annex_mapping_method":"Every retained LR/S record was individually read and mapped by behavioral lesson. Original dated text is preserved. This is a complete crosswalk of these 77 records, not a claim to have enumerated every unnumbered historical paragraph.",
  "numbered_disposition_counts":dict(collections.Counter(r['disposition'] for r in records if r['namespace']=='L')),
  "annex_disposition_counts":dict(collections.Counter(r['disposition'] for r in records if r['namespace']!='L')),
 },
 "families":families,"groups":groups,"records":records,"cases":cases,
 "supplemental_current_obligations":supplements,
 "source_provenance":{"numbered":MAIN['metadata']['provenance'],"annex":ANNEX['metadata']},
}
assert set(PAIRS)==set(g['id'] for g in MAIN['invariant_groups'])
assert set(ANNEX_MAP)==set(e['id'] for e in ANNEX['entries'])
assert set(ANNEX_TITLES)==set(ANNEX_MAP)
assert {r['id'] for r in records if r['namespace']=='L'}=={'L'+str(i) for i in range(215)}
assert len({r['id'] for r in records})==292
assert len({c['id'] for c in cases})==len(cases)
assert all(r['case_ids'] for r in records)
assert all(c['paired_case_id'] in {x['id'] for x in cases} for c in cases)
from coverage_rules import apply_review
apply_review(result, HERE.parent)
(HERE/'requirements.json').write_text(json.dumps(result,ensure_ascii=False,indent=2)+'\n')
summary={k:result['metadata'][k] for k in ('numbered_observations','annex_documentary_records','total_record_rows','groups','cases','positive_cases','negative_cases','numbered_disposition_counts','annex_disposition_counts')}
(HERE/'catalogue-verification.json').write_text(json.dumps({"schema":"rustright.catalogue-verification/1","status":"source_inventory_verified","checks":{"all_numbered_ids_once":True,"all_annex_ids_once":True,"all_records_have_controls":True,"all_cases_have_opposite_control":True,"runtime_passes_claimed":0},"counts":summary},indent=2)+'\n')
print(json.dumps(summary,indent=2))
