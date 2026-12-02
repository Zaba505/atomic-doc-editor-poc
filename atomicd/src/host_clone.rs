//! `HostClone`, the sidecar's [`Cloner`]: a port of the atomic-api path of
//! the CLI's clone (docs/sidecar.md SD19, §12.5).
//!
//! # The copied code
//!
//! `atomic-cli` has no library target, so its clone can't be called (W18).
//! This module ports it from `atomic-cli/src/commands/clone/command.rs` and
//! `atomic-cli/src/commands/clone/helpers.rs`, at commit
//! `bf9893adb57dccbaa8f7e14277e02d060d74bf53`:
//!
//! - from `command.rs`: `Clone::run_async` from "Initialize repository" on,
//!   and `view_manifest_from_pack`, `fetch_manifest_chain`,
//!   `change_objects_from_pack`, `download_missing_changes`,
//!   `reconcile_scaffold_view`, `remove_park_view`, `apply_manifests`,
//!   `import_and_report_sidecars` and `verify_convergence`;
//! - from `helpers.rs`: `save_downloaded_change`, `parse_remote_manifest` and
//!   `change_union`;
//! - `enter_workspace` from `atomic-cli/src/commands/workspace_txn.rs`, and
//!   `import_sidecars` from `atomic-cli/src/commands/sidecars.rs`, which
//!   `import_and_report_sidecars` calls.
//!
//! Moving the pin means diffing this module against those functions (R9).
//! The port differs from the CLI where §12.5 says it must:
//!
//! - **No printing**, no spinners and no progress bars. Progress goes to
//!   GetSetupState instead, and a CLI warning becomes a log line that names no
//!   slug, URL or hash (§12.10).
//! - **The view must be listed.** `list_view_refs()` must list the chosen
//!   view before anything is made. The CLI's "not found on remote — starting
//!   empty" path, which made an empty view, is `REASON_NOT_FOUND` here, and so
//!   is a pack with no manifest chain for the view.
//! - **No Git bootstrap, `--all-views`, `--download-only`,
//!   `--into-existing` or `--insecure`.**
//! - **The project URL and the identity are the sidecar's.** The server, org
//!   and token are resolved exactly as the listings resolve them (§12.4), and
//!   the token travels as the `Authorization` header `attach_identity` would
//!   attach; see [`crate::setup`] for why atomicd sets it itself. The one
//!   `HttpRemote` serves the view check, the pull and the convergence check,
//!   bounded per request by the clone timeout.
//! - **The scaffold view is the chosen view.** `Repository::init` makes a
//!   shared root `dev`. The port calls `Repository::init_with_view` with the
//!   chosen view instead, so a remote with only `main` leaves no local `dev`
//!   (R10); `reconcile_scaffold_view` still replaces a scaffold whose remote
//!   counterpart is a draft or has a parent.
//! - **The parking view never collides.** The CLI parks on the fixed name
//!   `atomic-clone-scaffold-park`; the port lengthens it when a view being
//!   cloned has that name, so such a view can still be cloned.
//! - **Any failure fails the clone.** The CLI keeps a partial clone when a
//!   change fails to save or apply, or `origin` can't be saved, and only
//!   warns; atomicd removes it (design.md D15). Identity adoption, sidecar
//!   import, the convergence check and the search index only warn, as in the
//!   CLI.
//!
//! # Threads
//!
//! The whole port runs on one thread of the blocking pool. Atomic's workspace
//! transaction lets nested repository operations reuse its locks only on the
//! thread that opened it, and the CLI holds it from `init` to the end, across
//! the network calls; those run on the same thread, through the runtime's
//! handle. Each network call stops at the clone's deadline or a shutdown, and
//! the port checks both between local steps. The thread holds a
//! [`crate::clone::Detached`] guard, so the clone's task waits for it before
//! it removes what the clone made.

use std::collections::{HashMap, HashSet};
use std::future::Future;
use std::io;
use std::sync::Arc;

use atomic_core::pristine::ViewScope;
use atomic_core::types::{Base32, Hash, SetId};
use atomic_objects::{ObjectFamily, SyncPack, SyncWants, ViewSnapshot};
use atomic_remote::{HttpRemote, RemoteError};
use atomic_repository::{
    Repository, RepositoryError, ViewManifest, WorkspaceTxnMode, WorkspaceTxnStart,
};
use tokio::runtime::Handle;
use tokio::time::Instant;

use crate::clone::{CloneFailure, CloneJob, Cloner, INTERRUPTED};
use crate::identity::SidecarIdentity;
use crate::setup::proto::Reason;
use crate::setup::{classify, redact, resolve, truncate, Kind, SetupError, Target, ORIGIN};

/// Progress steps, in the order the clone reports them (§12.5, Progress).
pub const STEP_CONNECTING: &str = "connecting";
/// Pulling the view's pack from `/code`.
pub const STEP_FETCHING: &str = "fetching";
/// Saving the pack's changes; the change counts move during this step.
pub const STEP_SAVING: &str = "saving";
/// Applying the view manifests, root to leaf.
pub const STEP_APPLYING: &str = "applying";
/// Making the view current and writing its files.
pub const STEP_MATERIALIZING: &str = "materializing";
/// Saving `origin`, importing sidecars, checking convergence and indexing.
pub const STEP_CONFIGURING: &str = "configuring";

/// The temporary view the scaffold is parked on while it is replaced: the
/// CLI's `SCAFFOLD_PARK_VIEW`. [`park_view_name`] lengthens it when a view
/// being cloned already has this name.
const SCAFFOLD_PARK_VIEW: &str = "atomic-clone-scaffold-park";

/// The most of a local error's own text a `REASON_CLONE` message carries.
const MAX_LOCAL_TEXT_BYTES: usize = 500;

/// Clones the project a `StartClone` chose, as the sidecar's identity.
pub struct HostClone {
    identity: Arc<SidecarIdentity>,
}

impl HostClone {
    /// A cloner that authenticates as `identity` (SD4).
    pub fn new(identity: Arc<SidecarIdentity>) -> Self {
        Self { identity }
    }
}

#[tonic::async_trait]
impl Cloner for HostClone {
    async fn clone_working_copy(&self, job: CloneJob) -> Result<(), CloneFailure> {
        let guard = job.detached.enter().await;
        let port = Port {
            handle: Handle::current(),
            identity: self.identity.clone(),
            job,
            saved: 0,
            total: 0,
        };
        tokio::task::spawn_blocking(move || {
            let _guard = guard;
            port.run()
        })
        .await
        .unwrap_or_else(|_| Err(failure(Reason::Clone, "the clone stopped unexpectedly")))
    }
}

/// One clone in progress, on its own thread.
struct Port {
    handle: Handle,
    identity: Arc<SidecarIdentity>,
    job: CloneJob,
    saved: u64,
    total: u64,
}

impl Port {
    fn run(mut self) -> Result<(), CloneFailure> {
        let workspace_slug = self.job.choice.workspace.clone();
        let project = self.job.choice.project.clone();
        let view = self.job.choice.view.clone();
        let path = self.job.path.clone();

        // §12.5 steps 2 and 3: resolve as the listings do, and refuse a view
        // the remote doesn't list, before anything is made.
        self.report(STEP_CONNECTING);
        let target = self.wait(resolve(&self.identity))?.map_err(from_setup)?;
        let url = target.project_url(&workspace_slug, &project);
        let timeout = self.job.deadline.saturating_duration_since(Instant::now());
        let remote = target.remote(&url, timeout).map_err(from_setup)?;
        let what = format!(
            "project '{project}' in workspace '{workspace_slug}' of org '{}'",
            target.org
        );
        let listed = self.remote(&target, &what, remote.list_view_refs())?;
        if !listed.iter().any(|listed| listed.name == view) {
            let mut names: Vec<&str> = listed.iter().map(|listed| listed.name.as_str()).collect();
            names.sort_unstable();
            let have = match names.as_slice() {
                [] => "it has no views".to_owned(),
                names => format!("its views are: {}", names.join(", ")),
            };
            // The names are the remote's, so they are scrubbed of the token
            // like any of its text.
            return Err(failure(
                Reason::NotFound,
                target.scrub(&format!("view '{view}' is not on {what}; {have}")),
            ));
        }

        // §12.5 step 4: create the path, or use the existing empty directory.
        self.check()?;
        make_directory(&self.job.path)?;

        // Initialize repository, and enter the workspace transaction for the
        // whole body.
        let mut repo =
            Repository::init_with_view(&path, &view).map_err(local("initializing it"))?;
        let workspace = match repo
            .begin_workspace_txn(WorkspaceTxnMode::Reconcile)
            .map_err(local("entering its workspace"))?
        {
            WorkspaceTxnStart::Ready(transaction) => transaction,
            WorkspaceTxnStart::Remediation(_) => {
                return Err(failure(
                    Reason::Clone,
                    "the new working copy's workspace needs remediation",
                ))
            }
        };
        let working_copy = workspace.working_copy();

        // One `/code` pull for the view, then project-identity adoption.
        self.report(STEP_FETCHING);
        let wants = SyncWants {
            refs: vec![view.clone()],
            haves: Vec::new(),
            refs_only: false,
        };
        let pack = self.remote(&target, &what, remote.sync_pull(&wants))?;
        let change_objects = change_objects_from_pack(&pack);
        match self.wait(libatomic::identity_transport::reconcile_after_fetch(
            &repo, &remote,
        ))? {
            Ok(report) if report.diverged.is_some() => tracing::warn!(
                "the remote's project identity differs from the new working copy's; keeping \
                 the local one"
            ),
            Ok(_) => {}
            Err(_) => tracing::warn!("project-identity adoption skipped"),
        }

        // The view's manifest chain, root to leaf. No chain is NOT_FOUND,
        // never an empty view.
        let manifests = fetch_manifest_chain(&pack, &view)
            .map_err(|message| failure(Reason::Remote, target.scrub(&message)))?
            .ok_or_else(|| {
                failure(
                    Reason::NotFound,
                    format!("the remote sent no manifest chain for view '{view}' of {what}"),
                )
            })?;

        // Save the missing changes from the pulled pack.
        let missing: Vec<Hash> = change_union(&manifests)
            .into_iter()
            .filter(|hash| !repo.has_change(hash))
            .collect();
        self.total = missing.len() as u64;
        self.report(STEP_SAVING);
        self.download_missing_changes(&repo, &change_objects, &missing)?;

        // Apply the chain root to leaf, each view with its declared identity.
        self.check()?;
        self.report(STEP_APPLYING);
        let park = park_view_name(&manifests);
        let outcomes =
            apply_manifests(&mut repo, &manifests, &park).map_err(local("applying the views"))?;
        let applied_views: HashSet<String> = outcomes
            .iter()
            .map(|outcome| outcome.view.clone())
            .collect();
        let applied = outcomes
            .last()
            .is_some_and(|leaf| leaf.already_present + leaf.replayed > 0);

        // Make the requested view current, and output the working copy.
        self.check()?;
        self.report(STEP_MATERIALIZING);
        repo.align_to_view(working_copy, &view)
            .map_err(local("making the view current"))?;
        repo.materialize(working_copy)
            .map_err(local("writing the working copy"))?;

        // Configure the remote as "origin", then the CLI's closing steps.
        self.check()?;
        self.report(STEP_CONFIGURING);
        repo.add_remote_default(ORIGIN, &url)
            .map_err(local("saving the remote"))?;
        import_sidecars(&repo, &pack);
        self.verify_convergence(&repo, &remote, &applied_views)?;
        remove_park_view(&mut repo, &park);
        if applied {
            build_indexes(&repo, working_copy, &path);
        }

        drop(workspace);
        drop(repo);
        Ok(())
    }

    /// Reports `step`, with the change counts so far.
    fn report(&self, step: &str) {
        self.job.progress.report(step, self.saved, self.total);
    }

    /// Fails once the clone has been cancelled or its deadline has passed.
    fn check(&self) -> Result<(), CloneFailure> {
        if self.job.cancel.is_cancelled() {
            return Err(failure(Reason::Interrupted, INTERRUPTED));
        }
        if Instant::now() >= self.job.deadline {
            return Err(timed_out());
        }
        Ok(())
    }

    /// Runs `call` on this thread, through the runtime's handle, until it
    /// finishes, the deadline passes or the clone is cancelled.
    fn wait<T>(&self, call: impl Future<Output = T>) -> Result<T, CloneFailure> {
        let mut cancel = self.job.cancel.clone();
        let deadline = self.job.deadline;
        self.handle.block_on(async move {
            tokio::select! {
                biased;
                () = cancel.cancelled() => Err(failure(Reason::Interrupted, INTERRUPTED)),
                () = tokio::time::sleep_until(deadline) => Err(timed_out()),
                outcome = call => Ok(outcome),
            }
        })
    }

    /// Runs a call to atomic.storage, putting a failure into atomicd's own
    /// words (§12.2): `what` names what was looked up, for `NOT_FOUND`.
    fn remote<T>(
        &self,
        target: &Target,
        what: &str,
        call: impl Future<Output = Result<T, RemoteError>>,
    ) -> Result<T, CloneFailure> {
        self.wait(call)?.map_err(|error| {
            // A request cut short by the clone timeout is the timeout.
            if Instant::now() >= self.job.deadline {
                return timed_out();
            }
            from_setup(target.describe(self.identity.name(), what, classify(&error)))
        })
    }

    /// Saves every change in `missing` from the pack, stopping at the first
    /// that is absent or fails to save.
    fn download_missing_changes(
        &mut self,
        repo: &Repository,
        change_objects: &HashMap<String, Vec<u8>>,
        missing: &[Hash],
    ) -> Result<(), CloneFailure> {
        for hash in missing {
            self.check()?;
            let key = hash.to_base32();
            let data = change_objects.get(&key).ok_or_else(|| {
                failure(
                    Reason::Remote,
                    format!("the remote's pack lacks change {key}"),
                )
            })?;
            // save_downloaded_change
            repo.import_change_bytes(hash, data)
                .map_err(local("saving a change"))?;
            self.saved += 1;
            self.report(STEP_SAVING);
        }
        Ok(())
    }

    /// Checks each applied view's effective set-id against the one the
    /// remote's inventory reports. A mismatch, or an inventory that can't be
    /// read, only warns, as in the CLI.
    fn verify_convergence(
        &self,
        repo: &Repository,
        remote: &HttpRemote,
        views: &HashSet<String>,
    ) -> Result<(), CloneFailure> {
        let Ok(inventory) = self.wait(remote.list_view_refs())? else {
            return Ok(());
        };
        for listed in inventory {
            let Some(expected) = listed.set_id.filter(|_| views.contains(&listed.name)) else {
                continue;
            };
            match repo.view_set_id(&listed.name) {
                Ok(local) if local.to_base32() == expected => {}
                Ok(_) => tracing::warn!(
                    "a cloned view's set-id differs from the remote's; the clone may be \
                     incomplete or divergent"
                ),
                Err(_) => tracing::warn!("a cloned view's set-id could not be computed"),
            }
        }
        Ok(())
    }
}

/// A failure for `reason`, its message through the one redaction function
/// (§12.10).
fn failure(reason: Reason, message: impl AsRef<str>) -> CloneFailure {
    CloneFailure::new(reason, redact(message.as_ref()))
}

fn timed_out() -> CloneFailure {
    failure(
        Reason::Timeout,
        "the clone took longer than its timeout, ATOMICD_CLONE_TIMEOUT",
    )
}

/// A local failure while doing `what`: `REASON_CLONE`, with the error's text.
fn local<E: std::fmt::Display>(what: &'static str) -> impl Fn(E) -> CloneFailure {
    move |error| {
        failure(
            Reason::Clone,
            format!(
                "the clone failed locally while {what}: {}",
                truncate(&error.to_string(), MAX_LOCAL_TEXT_BYTES)
            ),
        )
    }
}

/// A resolution or remote failure, as the listings word it, with its reason.
fn from_setup(error: SetupError) -> CloneFailure {
    let reason = match error.kind() {
        Kind::Config => Reason::Config,
        Kind::Auth => Reason::Auth,
        Kind::Offline => Reason::Offline,
        Kind::NotFound => Reason::NotFound,
        Kind::Remote => Reason::Remote,
        Kind::InvalidArgument
        | Kind::AlreadyConfigured
        | Kind::SetupInProgress
        | Kind::NotConfigured => Reason::Clone,
    };
    failure(reason, error.message())
}

/// Creates the working copy's directory, or accepts it when it is already an
/// empty directory. It never follows a symbolic link at the path.
fn make_directory(path: &std::path::Path) -> Result<(), CloneFailure> {
    let refused = || {
        failure(
            Reason::Clone,
            "the working copy's path is no longer missing or an empty directory",
        )
    };
    match std::fs::create_dir(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == io::ErrorKind::AlreadyExists => {
            let metadata = std::fs::symlink_metadata(path).map_err(|_| refused())?;
            let empty = metadata.is_dir()
                && std::fs::read_dir(path)
                    .map(|mut entries| entries.next().is_none())
                    .unwrap_or(false);
            if empty {
                Ok(())
            } else {
                Err(refused())
            }
        }
        Err(error) => Err(local("creating its directory")(error)),
    }
}

/// Index a pack's change objects into `base32 hash → bytes` for local save.
fn change_objects_from_pack(pack: &SyncPack) -> HashMap<String, Vec<u8>> {
    pack.objects
        .iter()
        .filter(|object| object.family == ObjectFamily::Change)
        .map(|object| (object.key.clone(), object.bytes.clone()))
        .collect()
}

/// One view's manifest from the pack: its ref's target, then that snapshot.
/// `Ok(None)` when the pack carries no ref or snapshot for `view`.
fn view_manifest_from_pack(pack: &SyncPack, view: &str) -> Result<Option<ViewManifest>, String> {
    let Some(target) = pack.refs.iter().find(|r| r.name == view) else {
        return Ok(None);
    };
    let Some(snapshot) = pack
        .objects
        .iter()
        .find(|o| o.family == ObjectFamily::View && o.key == target.new_target)
        .and_then(|o| ViewSnapshot::from_bytes(&o.bytes))
    else {
        return Ok(None);
    };
    let manifest = parse_remote_manifest(view, &snapshot.to_manifest_text(view))?;
    // The producer-integrity cross-check: the snapshot's own set-id must equal
    // the fold of its own change list.
    let mut fold = SetId::ZERO;
    for hash in &manifest.changes {
        fold = fold.add(hash);
    }
    if fold.to_base32() != snapshot.own_set_id {
        tracing::warn!("a remote view snapshot's set-id disagrees with its change list");
    }
    Ok(Some(manifest))
}

/// Parse and verify a view manifest from the remote: it parses, names the
/// requested view, and its declared state is the fold of its log.
fn parse_remote_manifest(view: &str, text: &str) -> Result<ViewManifest, String> {
    let manifest = ViewManifest::parse(text)
        .map_err(|error| format!("corrupt manifest for view '{view}': {error}"))?;
    if manifest.name != view {
        return Err(format!(
            "manifest name mismatch: requested view '{view}', the server sent '{}'",
            manifest.name
        ));
    }
    manifest
        .verify()
        .map_err(|error| format!("corrupt manifest for view '{view}': {error}"))?;
    Ok(manifest)
}

/// The requested view's manifest and its parent chain to the root, in
/// root-to-leaf order. `Ok(None)` when the pack has no manifest for the view;
/// a missing parent or a looping chain is an error.
fn fetch_manifest_chain(pack: &SyncPack, view: &str) -> Result<Option<Vec<ViewManifest>>, String> {
    let Some(leaf) = view_manifest_from_pack(pack, view)? else {
        return Ok(None);
    };
    let mut visited: HashSet<String> = HashSet::new();
    visited.insert(leaf.name.clone());
    let mut next_parent = leaf.parent.clone();
    let mut chain = vec![leaf];
    while let Some(parent) = next_parent {
        if !visited.insert(parent.clone()) {
            return Err(format!(
                "the view parent chain loops at '{parent}'; the remote's view metadata is \
                 corrupted"
            ));
        }
        let child = chain.last().map(|m| m.name.clone()).unwrap_or_default();
        let manifest = view_manifest_from_pack(pack, &parent)?.ok_or_else(|| {
            format!("view '{child}' declares parent '{parent}', but the remote has no such view")
        })?;
        next_parent = manifest.parent.clone();
        chain.push(manifest);
    }
    chain.reverse();
    Ok(Some(chain))
}

/// The union of change hashes across `manifests`, each once, at its first
/// occurrence.
fn change_union(manifests: &[ViewManifest]) -> Vec<Hash> {
    let mut seen: HashSet<Hash> = HashSet::new();
    let mut union = Vec::new();
    for manifest in manifests {
        for hash in &manifest.changes {
            if seen.insert(*hash) {
                union.push(*hash);
            }
        }
    }
    union
}

/// Removes an empty local view whose identity conflicts with the manifest
/// about to be applied: the scaffold `Repository::init` made. A view with
/// changes is left for `apply_view_manifest` to report.
fn reconcile_scaffold_view(
    repo: &mut Repository,
    manifest: &ViewManifest,
    park: &str,
) -> Result<(), RepositoryError> {
    if !repo.view_exists(&manifest.name)? {
        return Ok(());
    }
    let info = repo.get_view_info(&manifest.name)?;
    if info.scope == manifest.scope && info.parent_name == manifest.parent {
        return Ok(());
    }
    if info.change_count > 0 {
        return Ok(());
    }
    // The current view can't be deleted: park on a temporary root first.
    let working_copy = repo.require_working_copy_id()?;
    if repo.desired_view_name(working_copy)? == manifest.name {
        if !repo.view_exists(park)? {
            repo.create_shared_view(park)?;
        }
        repo.align_to_view(working_copy, park)?;
    }
    // Shared views can't be deleted directly; demote first.
    if info.scope.is_shared() {
        repo.set_view_scope(&manifest.name, ViewScope::Draft)?;
    }
    repo.delete_view(&manifest.name)
}

/// The parking view's name for cloning `manifests`: [`SCAFFOLD_PARK_VIEW`],
/// lengthened until no view in the chain has it. A view of that name on the
/// remote can then be cloned, and is never parked on or removed as the
/// parking view. (A departure from the CLI, which uses the fixed name.)
fn park_view_name(manifests: &[ViewManifest]) -> String {
    let mut park = SCAFFOLD_PARK_VIEW.to_owned();
    while manifests.iter().any(|manifest| manifest.name == park) {
        park.push('-');
    }
    park
}

/// Removes the parking view, if one was made. A leftover is cosmetic.
fn remove_park_view(repo: &mut Repository, park: &str) {
    if let Ok(true) = repo.view_exists(park) {
        let _ = repo.set_view_scope(park, ViewScope::Draft);
        if repo.delete_view(park).is_err() {
            tracing::warn!("the temporary parking view could not be removed");
        }
    }
}

/// Applies the manifests in order, replacing a conflicting scaffold first.
fn apply_manifests(
    repo: &mut Repository,
    manifests: &[ViewManifest],
    park: &str,
) -> Result<Vec<atomic_repository::ManifestApplyOutcome>, RepositoryError> {
    let mut outcomes = Vec::with_capacity(manifests.len());
    for manifest in manifests {
        reconcile_scaffold_view(repo, manifest, park)?;
        outcomes.push(repo.apply_view_manifest(manifest)?);
    }
    Ok(outcomes)
}

/// Imports the pack's provenance graphs and attestations. A corrupt or
/// mismatched sidecar only warns, so it never fails a clone whose changes are
/// all valid.
fn import_sidecars(repo: &Repository, pack: &SyncPack) {
    for object in &pack.objects {
        let Some(hash) = Hash::from_base32(object.key.as_bytes()) else {
            continue;
        };
        let saved = match object.family {
            ObjectFamily::Provenance => {
                match atomic_core::change::ProvenanceGraph::deserialize(&object.bytes) {
                    Ok((graph, computed)) if computed == hash => {
                        repo.save_provenance_graph(&graph).is_ok()
                    }
                    _ => false,
                }
            }
            ObjectFamily::Attest => {
                match atomic_core::change::Attestation::deserialize(&object.bytes) {
                    Ok((attestation, computed)) if computed == hash => {
                        repo.save_attestation(&attestation).is_ok()
                    }
                    _ => false,
                }
            }
            _ => continue,
        };
        if !saved {
            tracing::warn!("a sidecar object in the remote's pack was corrupt and was skipped");
        }
    }
}

/// The CLI's closing indexes: the vault, the knowledge graph and the content
/// search index. Each only warns.
fn build_indexes(
    repo: &Repository,
    working_copy: atomic_core::WorkingCopyId,
    root: &std::path::Path,
) {
    if repo.vault_dir().exists()
        && !repo.has_vault().unwrap_or(false)
        && repo.bootstrap_vault_from_working_copy().is_err()
    {
        tracing::warn!("the vault could not be bootstrapped from the cloned files");
    }
    if repo.init_kg().is_err() || repo.kg_enrich_from_vcs(working_copy).is_err() {
        tracing::warn!("the knowledge graph could not be enriched");
    }
    if atomic_repository::build_content_index(root).is_err() {
        tracing::warn!("the content search index could not be built");
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_failure_message_is_redacted() {
        let failure = failure(Reason::Remote, "see https://u:p@h/x");
        assert_eq!(failure.message, "see https://h/x");
    }

    #[test]
    fn setup_kinds_map_to_reasons() {
        for (kind, reason) in [
            (Kind::Config, Reason::Config),
            (Kind::Auth, Reason::Auth),
            (Kind::Offline, Reason::Offline),
            (Kind::NotFound, Reason::NotFound),
            (Kind::Remote, Reason::Remote),
        ] {
            assert_eq!(from_setup(SetupError::new(kind, "x")).reason, reason);
        }
    }

    #[test]
    fn the_parking_view_never_takes_a_cloned_views_name() {
        let manifest = |name: &str| ViewManifest {
            name: name.to_owned(),
            scope: ViewScope::Shared,
            parent: None,
            changes: Vec::new(),
            state: atomic_core::types::Merkle::ZERO,
        };
        assert_eq!(park_view_name(&[manifest("main")]), SCAFFOLD_PARK_VIEW);
        let taken = [
            manifest(SCAFFOLD_PARK_VIEW),
            manifest(&format!("{SCAFFOLD_PARK_VIEW}-")),
        ];
        assert_eq!(park_view_name(&taken), format!("{SCAFFOLD_PARK_VIEW}--"));
    }

    #[test]
    fn an_empty_pack_has_no_chain() {
        let pack = SyncPack {
            objects: Vec::new(),
            refs: Vec::new(),
        };
        assert!(fetch_manifest_chain(&pack, "main").unwrap().is_none());
    }

    #[test]
    fn a_non_empty_directory_is_refused_and_kept() {
        let dir = tempfile::TempDir::new().unwrap();
        std::fs::write(dir.path().join("keep"), "keep").unwrap();
        assert_eq!(
            make_directory(dir.path()).unwrap_err().reason,
            Reason::Clone
        );
        assert!(dir.path().join("keep").exists());
        let empty = dir.path().join("empty");
        std::fs::create_dir(&empty).unwrap();
        make_directory(&empty).unwrap();
        let fresh = dir.path().join("fresh");
        make_directory(&fresh).unwrap();
        assert!(fresh.is_dir());
    }
}
