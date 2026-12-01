//! RepositoryMutationService, with a Record handler that signs (docs/sidecar.md
//! SD5, §3.5).
//!
//! libatomic's Record handler never signs: `MutationImpl::record` builds its
//! `RecordOptions` without `with_signing_identity`, so every change recorded
//! through it is unsigned (docs/sidecar.md §3.5, B1). [`HostMutation`] answers
//! `Record` with its own copy of that handler, which signs every change with
//! the identity the sidecar loaded at startup, and which records as that
//! identity only. Every other method delegates to [`MutationImpl`] unchanged;
//! the allowlist keeps them off the socket (§3.3).
//!
//! # The copied code
//!
//! Copied from atomicdotdev/atomic at commit
//! `bf9893adb57dccbaa8f7e14277e02d060d74bf53` (docs/sidecar.md R2). Moving the
//! pin means diffing each of these against its upstream again:
//!
//! - [`HostMutation::record`] is `MutationImpl::record`
//!   (`libatomic/src/daemon/services.rs`), plus the call to
//!   `RecordOptions::with_signing_identity`.
//! - [`check_record_fence`] is `check_record_fence`, crate-private in the same
//!   file, unchanged.
//! - [`resolve_author_for`] is the author resolution of the same file,
//!   `resolve_author_for` and `resolve_author`, reduced to the sidecar's one
//!   identity: an explicit `author`, or an `identity_name` other than the
//!   sidecar's, is refused rather than honoured.
//! - The signing credentials are built as atomic-cli's
//!   `Record::resolve_signing_identity`
//!   (`atomic-cli/src/commands/record/builder.rs`) builds them; see
//!   [`SidecarIdentity::signing_identity`].
//! - [`default_ref`] is `default_ref`, crate-private in
//!   `libatomic/src/daemon/services.rs`, unchanged.
//!
//! Besides signing and the author, one more difference from upstream: a
//! refused Record returns before `DaemonState::log_rpc`, so libatomic's own
//! per-call log file has no line for it. atomicd's log layer still logs the
//! call and its code.
//!
//! Neither the copy nor the wrapper logs a request body, a secret key or a
//! DID.

use std::sync::Arc;

use atomic_core::change::{Author, ChangeHeader, Provenance};
use atomic_core::types::Base32;
use atomic_repository::record::RecordOptions;
use libatomic::daemon::convert::{author_proto, hash_proto, timestamp_proto};
use libatomic::daemon::sandbox_wire::hash_from_proto;
use libatomic::daemon::services::MutationImpl;
use libatomic::daemon::state::{domain_status, repository_error, DaemonState};
use libatomic::proto::repository_mutation_service_server::RepositoryMutationService;
use libatomic::proto::{
    expected_state, AddFilesRequest, AddFilesResponse, ApplyStashRequest, ApplyStashResponse,
    ChangeInfo, CreateStashRequest, CreateStashResponse, DropStashRequest, DropStashResponse,
    ErrorCode, ExpectedState, InsertChangesRequest, InsertChangesResponse, ListStashesRequest,
    ListStashesResponse, MoveFileRequest, MoveFileResponse, RecordFileError, RecordRequest,
    RecordResponse, RecordStatistics, RemoveFilesRequest, RemoveFilesResponse, RepositoryRef,
    ResponseMeta, RestoreRequest, RestoreResponse, ReviseRequest, ReviseResponse, UnrecordRequest,
    UnrecordResponse,
};
use tonic::{Request, Response, Status};

use crate::identity::SidecarIdentity;

/// The text of the `PERMISSION_DENIED` a Record that sets `author` gets.
pub const AUTHOR_REFUSED: &str =
    "atomicd records as its own identity; a Record cannot set an author";

/// The text of the `PERMISSION_DENIED` a Record that names an identity other
/// than the sidecar's gets.
pub const IDENTITY_REFUSED: &str =
    "atomicd records as its own identity; a Record cannot name another identity";

/// RepositoryMutationService over [`MutationImpl`], with its own `Record`
/// that signs every change with the sidecar's identity.
pub struct HostMutation {
    inner: MutationImpl,
    state: Arc<DaemonState>,
    identity: Arc<SidecarIdentity>,
}

impl HostMutation {
    /// Serves RepositoryMutationService over `state`, recording and signing
    /// as `identity`.
    pub fn new(state: Arc<DaemonState>, identity: Arc<SidecarIdentity>) -> Self {
        Self {
            inner: MutationImpl {
                state: state.clone(),
            },
            state,
            identity,
        }
    }
}

/// libatomic's `default_ref`, which is crate-private: the reference a request
/// without a `repository` resolves, and fails to. Copied unchanged at the
/// commit the module header names.
fn default_ref() -> RepositoryRef {
    RepositoryRef {
        authority: String::new(),
        repository_id: Vec::new(),
        workspace_id: None,
    }
}

/// Authorship for a record: always the sidecar's identity. Copied from
/// libatomic's `resolve_author_for` and `resolve_author`, where an explicit
/// wire author wins, then a named identity from the host's store, then the
/// store's default. Here the first two are refused, so that a caller can
/// neither choose who a change is attributed to nor who signs it (SD4, SD5).
fn resolve_author_for(
    identity: &SidecarIdentity,
    author: Option<&libatomic::proto::Author>,
    identity_name: Option<&str>,
) -> Result<Author, Status> {
    if author.is_some() {
        return Err(domain_status(ErrorCode::Forbidden, AUTHOR_REFUSED));
    }
    if let Some(name) = identity_name {
        if name != identity.name() {
            return Err(domain_status(ErrorCode::Forbidden, IDENTITY_REFUSED));
        }
    }
    Ok(identity.author())
}

/// Refuse unless the workspace's current view is at the state the caller
/// last saw: `expected` names the view's merkle root (or the view snapshot
/// carrying it), and the record response's `view_merkle` is the next call's
/// expected state. The other fence forms (generation, sequence) are
/// refused as unsupported-for-record — an unreadable fence must never
/// pass as a checked one.
///
/// Copied unchanged from libatomic's crate-private `check_record_fence`.
fn check_record_fence(
    repo: &atomic_repository::Repository,
    view: &str,
    expected: &ExpectedState,
) -> Result<(), Status> {
    use expected_state::Kind;
    let current = repo.get_view_info(view).map_err(repository_error)?.state;
    let (fenced_view, expected_root) = match &expected.kind {
        Some(Kind::MerkleRoot(hash)) => (view.to_string(), hash.clone()),
        Some(Kind::ViewSnapshot(snapshot)) => {
            let name = snapshot
                .view
                .as_ref()
                .and_then(|view| view.name.clone())
                .unwrap_or_else(|| view.to_string());
            let root = snapshot
                .own_merkle
                .clone()
                .or_else(|| snapshot.effective_state.clone())
                .ok_or_else(|| {
                    domain_status(ErrorCode::InvalidArgument, "the fence carries no state")
                })?;
            (name, root)
        }
        _ => {
            return Err(domain_status(
                ErrorCode::InvalidArgument,
                "Record fences on the view's merkle root (merkle_root or view_snapshot)",
            ))
        }
    };
    if fenced_view != view {
        return Err(domain_status(
            ErrorCode::ViewStale,
            format!("the fence names view '{fenced_view}' but the workspace is on '{view}'"),
        ));
    }
    let expected_root = hash_from_proto(Some(&expected_root)).map_err(|error| {
        domain_status(
            ErrorCode::InvalidArgument,
            format!("the fence's state hash: {error}"),
        )
    })?;
    if expected_root != current {
        return Err(domain_status(
            ErrorCode::ViewStale,
            format!(
                "view '{view}' has moved on (expected {}, at {}) — re-read and try again",
                expected_root.to_base32(),
                current.to_base32()
            ),
        ));
    }
    Ok(())
}

#[tonic::async_trait]
impl RepositoryMutationService for HostMutation {
    async fn add_files(
        &self,
        request: Request<AddFilesRequest>,
    ) -> Result<Response<AddFilesResponse>, Status> {
        self.inner.add_files(request).await
    }

    async fn remove_files(
        &self,
        request: Request<RemoveFilesRequest>,
    ) -> Result<Response<RemoveFilesResponse>, Status> {
        self.inner.remove_files(request).await
    }

    async fn move_file(
        &self,
        request: Request<MoveFileRequest>,
    ) -> Result<Response<MoveFileResponse>, Status> {
        self.inner.move_file(request).await
    }

    async fn restore(
        &self,
        request: Request<RestoreRequest>,
    ) -> Result<Response<RestoreResponse>, Status> {
        self.inner.restore(request).await
    }

    /// libatomic's `MutationImpl::record`, with the author resolved to the
    /// sidecar's identity and the change signed by it.
    async fn record(
        &self,
        request: Request<RecordRequest>,
    ) -> Result<Response<RecordResponse>, Status> {
        let request = request.into_inner();
        // Not upstream: refuse a caller-chosen author before anything is
        // resolved or locked, so a refusal never depends on the fence.
        let author = resolve_author_for(
            &self.identity,
            request.author.as_ref(),
            request.identity_name.as_deref(),
        )?;
        let signing = self.identity.signing_identity();
        let handle = self
            .state
            .resolve(request.repository.as_ref().unwrap_or(&default_ref()))?;
        self.state.log_rpc("Record", Some(&handle));
        let gate_handle = handle.clone();
        let _gate = gate_handle.exclusive().await;
        let message = request.message;
        let paths = request.paths;
        let meta = request.meta.unwrap_or_default();
        let expected = request.expected;
        let ai = request.ai_authorship;
        let skip_binary = request.skip_binary.unwrap_or(false);
        let max_file_size = request.max_file_size;
        let result = tokio::task::spawn_blocking(move || {
            if message.trim().is_empty() {
                return Err(domain_status(
                    ErrorCode::InvalidArgument,
                    "record message is empty",
                ));
            }
            // Reject an already stale request before workspace entry can
            // recover operations, adopt Git history, or capture pending work.
            // Drop this read handle before opening writable, and check again
            // under the retained workspace lease below for intervening writes.
            if let Some(expected) = &expected {
                let repo = handle.repository_readonly()?;
                let working_copy = repo.require_working_copy_id().map_err(repository_error)?;
                let view = repo
                    .desired_view_name(working_copy)
                    .map_err(repository_error)?;
                check_record_fence(&repo, &view, expected)?;
            }
            let header = ChangeHeader::builder()
                .message(message.clone())
                .author(author)
                .build();
            // Not upstream: sign the change as the sidecar's identity.
            let mut options = RecordOptions::new()
                .message(message.clone())
                .with_skip_binary(skip_binary)
                .with_signing_identity(signing);
            if let Some(max_file_size) = max_file_size {
                options = options.with_max_file_size(max_file_size);
            }
            if !paths.is_empty() {
                options = options.paths(paths.clone());
            }
            let (repo, workspace) =
                handle.workspace_repository(atomic_repository::WorkspaceTxnMode::Reconcile)?;
            let working_copy = workspace.working_copy();
            let view = workspace.view().name.clone();
            // The fence: the workspace's current view must be at the state
            // the caller last saw — a stale expectation means someone
            // recorded in between, and this caller's read is no longer
            // current. The response's view_merkle is that next state.
            if let Some(expected) = &expected {
                check_record_fence(&repo, &view, expected)?;
            }
            // The AI authorship, when the caller carries it: the change's
            // provenance says what assisted it (vendor, model, tool,
            // suggestion, tokens, session). Absent → human-authored.
            if let Some(ai) = &ai {
                options = options.add_provenance(Provenance::from_authorship_parts(
                    &atomic_core::change::AuthorshipParts {
                        provider: ai.provider.clone(),
                        model: ai.model.clone(),
                        tool: ai.tool.clone(),
                        suggestion_type: ai.suggestion_type.clone(),
                        input_tokens: ai.input_tokens,
                        output_tokens: ai.output_tokens,
                        request_id: ai.request_id.clone(),
                        session_id: ai.session_id.clone(),
                    },
                ));
            }
            let outcome = repo
                .record(working_copy, header, options)
                .map_err(|error| {
                    let mut status = domain_status(ErrorCode::ChangeRejected, error.to_string());
                    if let atomic_repository::RecordError::FileTooLarge { path, size, limit } =
                        error
                    {
                        status.metadata_mut().insert(
                            "atomic-record-error",
                            "file-too-large".parse().expect("static metadata"),
                        );
                        status.metadata_mut().insert_bin(
                            "atomic-file-path-bin",
                            tonic::metadata::MetadataValue::from_bytes(path.as_bytes()),
                        );
                        status.metadata_mut().insert(
                            "atomic-file-size",
                            size.to_string().parse().expect("numeric metadata"),
                        );
                        status.metadata_mut().insert(
                            "atomic-file-limit",
                            limit.to_string().parse().expect("numeric metadata"),
                        );
                    }
                    status
                })?;
            let change = outcome.change();
            Ok::<_, Status>(RecordResponse {
                change: Some(ChangeInfo {
                    hash: Some(hash_proto(outcome.hash())),
                    message: Some(change.hashed.header.message.clone()),
                    description: change.hashed.header.description.clone(),
                    authors: change
                        .hashed
                        .header
                        .authors
                        .iter()
                        .map(author_proto)
                        .collect(),
                    recorded_at: Some(timestamp_proto(change.hashed.header.timestamp)),
                    dependencies: Vec::new(),
                    graph_section_count: 0,
                    semantic_section_count: 0,
                    content_chunk_count: 0,
                    has_provenance: change.has_provenance(),
                    has_unhashed: change.unhashed.is_some(),
                    has_signature: change.signature.is_some(),
                }),
                view_merkle: outcome.new_state().map(|state| hash_proto(&state)),
                view: Some(view),
                statistics: Some(RecordStatistics {
                    files_recorded: outcome.stats().files_recorded as u64,
                    directories_recorded: outcome.stats().directories_recorded as u64,
                    hunks_created: outcome.stats().hunks_created as u64,
                    vertices_added: outcome.stats().vertices_added as u64,
                    edges_modified: outcome.stats().edges_modified as u64,
                    content_bytes: outcome.stats().content_bytes,
                    lines_added: outcome.stats().lines_added as u64,
                    lines_deleted: outcome.stats().lines_deleted as u64,
                    lines_modified: outcome.stats().lines_modified as u64,
                    tokens_added: outcome.stats().tokens_added as u64,
                    tokens_deleted: outcome.stats().tokens_deleted as u64,
                    tokens_replaced: outcome.stats().tokens_replaced as u64,
                }),
                recorded_paths: outcome.recorded_files().to_vec(),
                skipped_paths: outcome.skipped_files().to_vec(),
                file_errors: outcome
                    .errors()
                    .iter()
                    .map(|(path, message)| RecordFileError {
                        path: path.clone(),
                        message: message.clone(),
                    })
                    .collect(),
                meta: Some(ResponseMeta {
                    request_id: meta.request_id,
                    replayed: false,
                    snapshot: None,
                }),
            })
        })
        .await
        .map_err(|error| Status::internal(format!("record task failed: {error}")))??;
        Ok(Response::new(result))
    }

    async fn revise(
        &self,
        request: Request<ReviseRequest>,
    ) -> Result<Response<ReviseResponse>, Status> {
        self.inner.revise(request).await
    }

    async fn insert_changes(
        &self,
        request: Request<InsertChangesRequest>,
    ) -> Result<Response<InsertChangesResponse>, Status> {
        self.inner.insert_changes(request).await
    }

    async fn unrecord(
        &self,
        request: Request<UnrecordRequest>,
    ) -> Result<Response<UnrecordResponse>, Status> {
        self.inner.unrecord(request).await
    }

    async fn create_stash(
        &self,
        request: Request<CreateStashRequest>,
    ) -> Result<Response<CreateStashResponse>, Status> {
        self.inner.create_stash(request).await
    }

    async fn apply_stash(
        &self,
        request: Request<ApplyStashRequest>,
    ) -> Result<Response<ApplyStashResponse>, Status> {
        self.inner.apply_stash(request).await
    }

    async fn list_stashes(
        &self,
        request: Request<ListStashesRequest>,
    ) -> Result<Response<ListStashesResponse>, Status> {
        self.inner.list_stashes(request).await
    }

    async fn drop_stash(
        &self,
        request: Request<DropStashRequest>,
    ) -> Result<Response<DropStashResponse>, Status> {
        self.inner.drop_stash(request).await
    }
}
