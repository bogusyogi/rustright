//! The code-signing identity every install entry reads back before anything live is touched (RA-11).

use super::*;

/// Code identity read from `codesign -dv --verbose=2` output.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CodesignIdentity {
    pub identifier: Option<String>,
    pub team_identifier: Option<String>,
}

/// Parses `Identifier=` and `TeamIdentifier=` lines. A `TeamIdentifier` of `not set` is the ad-hoc case.
pub fn parse_codesign_output(text: &str) -> CodesignIdentity {
    let mut identity = CodesignIdentity { identifier: None, team_identifier: None };
    for line in text.lines() {
        let line = line.trim();
        if let Some(value) = line.strip_prefix("TeamIdentifier=") {
            identity.team_identifier = Some(value.trim().to_owned());
        } else if let Some(value) = line.strip_prefix("Identifier=") {
            identity.identifier = Some(value.trim().to_owned());
        }
    }
    identity
}

/// Requires identifier `rustright-broker` and the enrolled team [`BROKER_TEAM_ID`] (not merely a
/// non-empty team), so macOS TCC sees a stable code identity across builds.
pub fn check_developer_id(identity: &CodesignIdentity) -> RkResult<()> {
    let team_ok = identity.team_identifier.as_deref() == Some(BROKER_TEAM_ID);
    if identity.identifier.as_deref() == Some(BROKER_STEM) && team_ok {
        return Ok(());
    }
    Err(RkError::new(format!(
        "stage refused: broker binary is not Developer-ID signed (found Identifier={}, TeamIdentifier={}); \
         an ad-hoc broker gets a new code identity each build and macOS TCC re-prompts for removable-volume access \
         (EXTERNAL_ROOT_UNREADABLE EPERM). Sign with \"Developer ID Application\" team {BROKER_TEAM_ID} (identifier {BROKER_STEM}) via the RightKit signing agent, or pass --allow-unsigned for tests/labs",
        identity.identifier.as_deref().unwrap_or("<missing>"),
        identity.team_identifier.as_deref().unwrap_or("<missing>"),
    )))
}

/// The one canonical expected code-signing identity of every broker form (RA-11). The team id, both identifiers and both canonical designated
/// requirements live only in `rustright_config::identity::signing`; this enum selects between them.
/// `tools/install/mac-local-stage.sh` reads [`expected_identity_report`] from the installer and never carries its own copy.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum IdentityForm {
    /// The bare `rustright-broker` executable (labs, `--broker-binary`).
    Bare,
    /// The `RustRight Broker.app` bundle (macOS production form).
    Bundle,
}

impl IdentityForm {
    /// The code-signing identifier the form must carry.
    pub fn identifier(self) -> &'static str {
        match self {
            Self::Bare => rustright_config::identity::signing::BARE_IDENTIFIER,
            Self::Bundle => rustright_config::identity::signing::BUNDLE_IDENTIFIER,
        }
    }

    /// The canonical designated requirement in requirement-language source form (what `codesign -R=<text>` accepts). `codesign -d -r-` prints the
    /// same requirement with each `exists` as `/* exists */`; [`check_designated_requirement_for`] normalizes that back before comparing.
    pub fn canonical_designated_requirement(self) -> String {
        rustright_config::identity::signing::designated_requirement(self.identifier())
    }

    /// The `codesign -R=<text>` source of the canonical requirement.
    pub fn requirement_source(self) -> String {
        self.canonical_designated_requirement()
    }

    /// The one `-R` argument handed to `codesign --verify`: `=` introduces inline requirement text.
    fn verify_argument(self) -> String {
        format!("-R={}", self.requirement_source())
    }
}

/// What the OS reported for one verified signed object: the evidence of a passed [`require_expected_identity`]. Rollback readback records it for the
/// restored live runtime so the prior identity is shown, not assumed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct IdentityReadback {
    pub form: IdentityForm,
    pub path: PathBuf,
    pub identifier: String,
    pub team_identifier: String,
    /// The designated requirement `codesign -d -r-` printed, normalized (annotations dropped, whitespace collapsed).
    pub designated_requirement: String,
}

/// Machine-readable expected identity for the signing and install scripts (one `key=value` per line; see `rustright_config::identity::signing::report`).
/// `rustright-install expected-identity` prints it (the `main.rs` edge); the scripts match against that output, never against their own constants.
pub fn expected_identity_report() -> String {
    rustright_config::identity::signing::report()
}

/// The printed designated requirement of `codesign -d -r-` output, normalized: `/* exists */` (how codesign prints the `exists` operator) becomes
/// `exists`, every other `/* ... */` annotation is dropped, and whitespace collapses. `None` when no `designated =>` line exists or a comment is
/// unterminated.
fn printed_requirement(text: &str) -> Option<String> {
    let line = text.lines().find_map(|line| line.trim().strip_prefix("designated =>"))?;
    strip_requirement_comments(line)
}

/// Normalizes a printed requirement: `/* exists */` becomes `exists`, every other `/* ... */` annotation is dropped, and whitespace collapses.
/// `None` for an unterminated comment.
fn strip_requirement_comments(text: &str) -> Option<String> {
    let mut expression = String::new();
    let mut rest = text;
    while let Some(start) = rest.find("/*") {
        expression.push_str(&rest[..start]);
        expression.push(' ');
        let end = rest[start + 2..].find("*/")?;
        if rest[start + 2..start + 2 + end].trim() == "exists" {
            expression.push_str("exists ");
        }
        rest = &rest[start + 2 + end + 2..];
    }
    expression.push_str(rest);
    Some(expression.split_whitespace().collect::<Vec<_>>().join(" "))
}

/// Splits a requirement at its top-level ` and `, never inside a quoted string, so a quoted value cannot smuggle clauses past the comparison.
fn split_conjunction(text: &str) -> Vec<String> {
    let chars: Vec<char> = text.chars().collect();
    let mut clauses = Vec::new();
    let mut current = String::new();
    let mut quoted = false;
    let mut index = 0;
    while index < chars.len() {
        if chars[index] == '"' {
            quoted = !quoted;
        }
        if !quoted && chars[index..].starts_with(&[' ', 'a', 'n', 'd', ' ']) {
            clauses.push(std::mem::take(&mut current));
            index += 5;
            continue;
        }
        current.push(chars[index]);
        index += 1;
    }
    clauses.push(current);
    clauses
}

/// One clause in comparison form: the team value without its quotes. The source form quotes it, as the requirement language needs for a value that
/// starts with a digit (`codesign -R` refuses `= 6KLGD3LLKF`), and codesign prints it either way.
fn canonical_clause(clause: &str) -> String {
    const TEAM_CLAUSE: &str = "certificate leaf[subject.OU] = ";
    match clause.strip_prefix(TEAM_CLAUSE) {
        Some(value) => format!("{TEAM_CLAUSE}{}", value.trim_matches('"')),
        None => clause.to_owned(),
    }
}

/// RA-11: requires the COMPLETE designated requirement (`codesign -d -r-` output) to equal the form's canonical requirement, clause by clause: the same
/// conjunction, in the same order, with no extra clause (a same-team, same-identifier requirement that adds `and cdhash ...` or any other conjunct is a
/// different requirement and refuses), no missing clause, no `or` / `not`, and no requirement at all refuses. The identity lines of `-dv` are display only;
/// the designated requirement is what TCC and launchd match on.
pub fn check_designated_requirement_for(text: &str, form: IdentityForm) -> RkResult<()> {
    let expected = form.requirement_source();
    let refuse = |why: String| {
        RkError::new(format!(
            "stage refused: the designated requirement is not exactly \"{expected}\" ({why}); \
             sign with \"Developer ID Application\" team {BROKER_TEAM_ID} via the RightKit signing agent, or pass --allow-unsigned for tests/labs"
        ))
    };
    if !text.lines().any(|line| line.trim().starts_with("designated =>")) {
        return Err(refuse("codesign printed no designated requirement".to_owned()));
    }
    let Some(normalized) = printed_requirement(text) else {
        return Err(refuse("unterminated comment".to_owned()));
    };
    if normalized.split(' ').any(|word| word == "or" || word == "not") {
        return Err(refuse(format!("it is not a plain conjunction: {normalized}")));
    }
    let actual: Vec<String> = split_conjunction(&normalized).iter().map(|clause| canonical_clause(clause)).collect();
    let wanted: Vec<String> = split_conjunction(&expected).iter().map(|clause| canonical_clause(clause)).collect();
    if actual == wanted {
        return Ok(());
    }
    let missing: Vec<&String> = wanted.iter().filter(|clause| !actual.contains(clause)).collect();
    let extra: Vec<&String> = actual.iter().filter(|clause| !wanted.contains(clause)).collect();
    Err(refuse(format!("missing clauses {missing:?}, extra clauses {extra:?}; found: {normalized}")))
}

/// [`check_designated_requirement_for`] the bare broker form with `identifier` (which must be [`BROKER_STEM`]).
pub fn check_designated_requirement(text: &str, identifier: &str) -> RkResult<()> {
    if identifier != BROKER_STEM {
        return Err(RkError::new(format!("stage refused: no canonical designated requirement exists for identifier {identifier}")));
    }
    check_designated_requirement_for(text, IdentityForm::Bare)
}

/// RA-11: a bare broker binary on macOS must pass [`require_developer_id`] unless the operator passed `--allow-unsigned`. One gate for every path that stages
/// or cuts over a bare `--broker-binary`; a bundle has its own gate ([`require_install_identity`] covers both) and other platforms have no codesign.
pub fn require_signed_bare_broker(runner: &dyn crate::runner::CommandRunner, platform: Platform, bundle: Option<&Path>, broker: &Path, allow_unsigned: bool) -> RkResult<()> {
    if platform != Platform::Darwin || bundle.is_some() || allow_unsigned {
        return Ok(());
    }
    require_developer_id(runner, broker)
}

/// The identity gate of EVERY install entry (standalone `stage`, `cutover`, `activate`), bare or bundle: on macOS a bundle is verified as
/// [`IdentityForm::Bundle`] (never skippable), a bare binary as [`IdentityForm::Bare`] unless `allow_unsigned` (tests and labs). Windows has no codesign: the
/// broker must carry a valid Authenticode signature ([`require_authenticode_signature`]) unless `allow_unsigned`, and returns `Ok(None)` (no readback). Other
/// platforms return `Ok(None)`. Run it BEFORE anything live is stopped or touched; a refusal means the live broker was never disturbed.
pub fn require_install_identity(runner: &dyn crate::runner::CommandRunner, platform: Platform, bundle: Option<&Path>, broker: &Path, allow_unsigned: bool) -> RkResult<Option<IdentityReadback>> {
    if platform == Platform::Windows {
        if !allow_unsigned {
            require_authenticode_signature(runner, broker)?;
        }
        return Ok(None);
    }
    if platform != Platform::Darwin {
        return Ok(None);
    }
    match bundle {
        Some(bundle) => read_back_expected_identity(runner, bundle, IdentityForm::Bundle).map(Some),
        None if allow_unsigned => Ok(None),
        None => read_back_expected_identity(runner, broker, IdentityForm::Bare).map(Some),
    }
}

/// Windows counterpart of the codesign gate: `Get-AuthenticodeSignature` must report status `Valid` for `path` (a signature that is missing, corrupt,
/// untrusted or not matching the file's bytes reports another status). Any other status, a failed or unstartable PowerShell, or empty output refuses.
pub fn require_authenticode_signature(runner: &dyn crate::runner::CommandRunner, path: &Path) -> RkResult<()> {
    // A PowerShell 7 parent leaves its own module path in PSModulePath, and Windows PowerShell then cannot load Microsoft.PowerShell.Security: the
    // child takes the machine's module path first.
    let command = format!(
        "$env:PSModulePath = [Environment]::GetEnvironmentVariable('PSModulePath', 'Machine'); (Get-AuthenticodeSignature -LiteralPath '{}').Status",
        crate::task::quote_powershell(&path.to_string_lossy())
    );
    let output = runner.run("powershell", &["-NoProfile", "-NonInteractive", "-Command", &command])?;
    let status = output.stdout.trim();
    if output.status == 0 && status == "Valid" {
        return Ok(());
    }
    Err(RkError::new(format!(
        "stage refused: {} has no valid Authenticode signature (status {:?}, exit {}, {}); sign it with the Windows publisher certificate via the RightKit signing agent, or pass --allow-unsigned for tests/labs",
        path.display(),
        status,
        output.status,
        output.stderr.trim()
    )))
}

/// The identity readback of a whole runtime directory (the live `runtime`, a restored prior, or a staged `runtime.next`): the bundle inside it when it
/// holds one, otherwise the bare broker unless `allow_unsigned`. Rollback calls this on the restored live runtime so the prior runtime's actual signer is
/// read back and compared against the same canonical identity as the candidate; `allow_unsigned` must be the value the prior runtime was installed
/// with. On Windows the runtime's broker executable must carry a valid Authenticode signature unless `allow_unsigned`; other platforms return `Ok(None)`.
pub fn require_runtime_identity(runner: &dyn crate::runner::CommandRunner, runtime_dir: &Path, platform: Platform, allow_unsigned: bool) -> RkResult<Option<IdentityReadback>> {
    if platform == Platform::Windows {
        if !allow_unsigned {
            require_authenticode_signature(runner, &runtime_dir.join(binary_name(BROKER_STEM, platform)))?;
        }
        return Ok(None);
    }
    if platform != Platform::Darwin {
        return Ok(None);
    }
    let bundle = runtime_dir.join(BROKER_BUNDLE_DIR);
    if fs::symlink_metadata(&bundle).is_ok_and(|metadata| metadata.is_dir()) {
        return read_back_expected_identity(runner, &bundle, IdentityForm::Bundle).map(Some);
    }
    if allow_unsigned {
        return Ok(None);
    }
    read_back_expected_identity(runner, &runtime_dir.join(binary_name(BROKER_STEM, platform)), IdentityForm::Bare).map(Some)
}

/// The full identity gate for one signed object, in order: `codesign -dv --verbose=2 <path>` (Identifier and enrolled team), `codesign --verify --strict
/// [--deep] -R=<canonical requirement> <path>` (the OS proves the signature valid and the requirement satisfied), then `codesign -d -r- <path>`
/// whose printed designated requirement must equal the canonical one clause for clause. Any failure refuses. Signature verification and identity
/// comparison are separate steps, and both must pass.
pub fn read_back_expected_identity(runner: &dyn crate::runner::CommandRunner, path: &Path, form: IdentityForm) -> RkResult<IdentityReadback> {
    let text = path.to_string_lossy();
    let subject = match form {
        IdentityForm::Bare => "broker binary",
        IdentityForm::Bundle => "broker bundle",
    };
    let output = runner.run("/usr/bin/codesign", &["-dv", "--verbose=2", text.as_ref()])?;
    if output.status != 0 {
        return Err(RkError::new(format!(
            "stage refused: codesign could not read {} ({}); sign with \"Developer ID Application\" (identifier {}) via the RightKit signing agent, or pass --allow-unsigned for tests/labs",
            path.display(),
            output.stderr.trim(),
            form.identifier()
        )));
    }
    let identity = parse_codesign_output(&format!("{}\n{}", output.stderr, output.stdout));
    match form {
        IdentityForm::Bare => check_developer_id(&identity)?,
        IdentityForm::Bundle => check_bundle_developer_id(&identity)?,
    }
    let argument = form.verify_argument();
    let flags: &[&str] = match form {
        IdentityForm::Bare => &["--verify", "--strict"],
        IdentityForm::Bundle => &["--verify", "--deep", "--strict"],
    };
    let mut verify_args: Vec<&str> = flags.to_vec();
    verify_args.push(&argument);
    verify_args.push(text.as_ref());
    let verify = runner.run("/usr/bin/codesign", &verify_args)?;
    if verify.status != 0 {
        return Err(RkError::new(format!(
            "stage refused: codesign {} failed for {} ({}); the {subject} must be validly signed and satisfy the canonical designated requirement",
            flags.join(" "),
            path.display(),
            verify.stderr.trim()
        )));
    }
    let requirement = runner.run("/usr/bin/codesign", &["-d", "-r-", text.as_ref()])?;
    if requirement.status != 0 {
        return Err(RkError::new(format!("stage refused: codesign -d -r- failed for {} ({})", path.display(), requirement.stderr.trim())));
    }
    let printed = format!("{}\n{}", requirement.stdout, requirement.stderr);
    check_designated_requirement_for(&printed, form)?;
    Ok(IdentityReadback {
        form,
        path: path.to_path_buf(),
        identifier: identity.identifier.unwrap_or_default(),
        team_identifier: identity.team_identifier.unwrap_or_default(),
        designated_requirement: printed_requirement(&printed).unwrap_or_default(),
    })
}

/// [`read_back_expected_identity`] without the readback value.
pub fn require_expected_identity(runner: &dyn crate::runner::CommandRunner, path: &Path, form: IdentityForm) -> RkResult<()> {
    read_back_expected_identity(runner, path, form).map(|_| ())
}

/// Verifies a bare broker binary against [`IdentityForm::Bare`] (see [`require_expected_identity`]).
pub fn require_developer_id(runner: &dyn crate::runner::CommandRunner, broker: &Path) -> RkResult<()> {
    require_expected_identity(runner, broker, IdentityForm::Bare)
}

/// Requires the broker bundle's code-signing Identifier to be [`BROKER_BUNDLE_ID`] and the enrolled team [`BROKER_TEAM_ID`].
pub fn check_bundle_developer_id(identity: &CodesignIdentity) -> RkResult<()> {
    let team_ok = identity.team_identifier.as_deref() == Some(BROKER_TEAM_ID);
    if identity.identifier.as_deref() == Some(BROKER_BUNDLE_ID) && team_ok {
        return Ok(());
    }
    Err(RkError::new(format!(
        "stage refused: broker bundle is not Developer-ID signed as {BROKER_BUNDLE_ID} (found Identifier={}, TeamIdentifier={}); \
         macOS TCC keys the removable-volume grant to this bundle identity. Sign the whole .app with \"Developer ID Application\" team {BROKER_TEAM_ID} via the RightKit signing agent, or pass --allow-unsigned with --broker-binary for tests/labs",
        identity.identifier.as_deref().unwrap_or("<missing>"),
        identity.team_identifier.as_deref().unwrap_or("<missing>"),
    )))
}

/// Verifies a pre-signed broker bundle against [`IdentityForm::Bundle`] (see [`require_expected_identity`]).
pub fn require_developer_id_bundle(runner: &dyn crate::runner::CommandRunner, bundle: &Path) -> RkResult<()> {
    require_expected_identity(runner, bundle, IdentityForm::Bundle)
}
