//! The caller and contract checks in front of every call (docs/sidecar.md
//! §3.4, SD7).
//!
//! libatomic enforces none of its contract's transport rules, so anyone who can
//! open the socket could call `Shutdown`, `CompactDatabase` or a sandbox
//! method. [`CheckLayer`] wraps the router and runs five checks on every
//! request, in this order, before any handler sees it:
//!
//! 1. the peer's UID is the sidecar's own UID, else `PERMISSION_DENIED`;
//! 2. the method is on [`ALLOWED_METHODS`], else `PERMISSION_DENIED`;
//! 3. every method but those on [`UNVERSIONED_METHODS`] carries
//!    `x-atomic-contract-version: 2`, else `FAILED_PRECONDITION` with an
//!    `atomic:PROTOCOL_VERSION_MISMATCH: ` message;
//! 4. no [`CREDENTIAL_KEYS`] metadata is sent, else `PERMISSION_DENIED`;
//! 5. until the sidecar is `READY`, the method is on [`PHASELESS_METHODS`],
//!    else `FAILED_PRECONDITION` with an `atomicd:NOT_CONFIGURED: ` message
//!    (§3.4, check 6, added by §12.3; check 5 there is the handlers' own).
//!
//! The phase check comes last, so a method off the allowlist is
//! `PERMISSION_DENIED` in every phase.
//!
//! It is a tower layer rather than a tonic interceptor because tonic strips the
//! method path before an interceptor runs. Each refusal is logged with the
//! method path and the check that refused it, and never with a metadata value.

use std::sync::Arc;
use std::task::{Context, Poll};

use futures_util::future::{self, Either, Ready};
use tonic::transport::server::UdsConnectInfo;
use tower::{Layer, Service};

use crate::phase::Setup;
use crate::setup::{Kind, SetupError};

/// The only methods served. Every other path is refused with
/// `PERMISSION_DENIED`. This is a constant, not a setting (docs/sidecar.md
/// §3.3, extended by §12.2 with atomicd's own setup service).
pub const ALLOWED_METHODS: [&str; 16] = [
    HEALTH,
    GET_CAPABILITIES,
    "/atomic.DaemonService/ResolveRepository",
    "/atomic.RepositoryQueryService/Status",
    "/atomic.RepositoryQueryService/GetChange",
    "/atomic.RepositoryMutationService/Record",
    "/atomic.ViewService/ListViews",
    "/atomic.ViewService/CreateView",
    "/atomic.ViewService/SwitchView",
    "/atomic.SyncService/ListRemotes",
    "/atomic.SyncService/PushChanges",
    SETUP_METHODS[0],
    SETUP_METHODS[1],
    SETUP_METHODS[2],
    SETUP_METHODS[3],
    SETUP_METHODS[4],
];

/// atomicd's own setup service (docs/sidecar.md §12.2). Every check applies to
/// them unchanged: they need the contract version like any other method.
pub const SETUP_METHODS: [&str; 5] = [
    "/atomicd.setup.v1.SetupService/GetSetupState",
    "/atomicd.setup.v1.SetupService/ListWorkspaces",
    "/atomicd.setup.v1.SetupService/ListProjects",
    "/atomicd.setup.v1.SetupService/ListRemoteViews",
    "/atomicd.setup.v1.SetupService/StartClone",
];

/// The allowed methods that need no contract version: the healthcheck and the
/// version check have to work before a client knows which version it speaks.
pub const UNVERSIONED_METHODS: [&str; 2] = [HEALTH, GET_CAPABILITIES];

/// The allowed methods served in every phase: the healthcheck, the version
/// check and the setup service (docs/sidecar.md §12.2). Every other allowed
/// method needs a registered repository, so it is refused until the sidecar
/// is `READY`.
pub const PHASELESS_METHODS: [&str; 7] = [
    HEALTH,
    GET_CAPABILITIES,
    SETUP_METHODS[0],
    SETUP_METHODS[1],
    SETUP_METHODS[2],
    SETUP_METHODS[3],
    SETUP_METHODS[4],
];

/// The text of the `NOT_CONFIGURED` a repository method gets before the
/// sidecar is `READY`. The status's message is `atomicd:NOT_CONFIGURED: `
/// followed by it.
pub const NOT_CONFIGURED: &str =
    "there is no working copy yet; choose a project to clone with the setup service first";

const HEALTH: &str = "/atomic.DaemonService/Health";
const GET_CAPABILITIES: &str = "/atomic.DaemonService/GetCapabilities";

/// The metadata key that names the contract version a caller speaks.
pub const CONTRACT_VERSION_KEY: &str = "x-atomic-contract-version";

/// The one contract version served.
pub const CONTRACT_VERSION: &str = "2";

/// Metadata keys a request may not carry. libatomic treats a request without a
/// sandbox grant as a trusted local caller, and this sidecar has no other
/// kind, so a caller sending credentials has mistaken what it is talking to.
pub const CREDENTIAL_KEYS: [&str; 2] = ["authorization", "x-atomic-sandbox-token-bin"];

/// The prefix of the message a call without the right contract version is
/// refused with, in libatomic's `atomic:<CODE>: <text>` format.
pub const VERSION_MISMATCH_PREFIX: &str = "atomic:PROTOCOL_VERSION_MISMATCH: ";

/// Which check refused a call.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Refusal {
    /// The peer is another user, or its credentials are unknown.
    PeerUid,
    /// The method is not on [`ALLOWED_METHODS`].
    Method,
    /// The contract version is missing or is not [`CONTRACT_VERSION`].
    ContractVersion,
    /// The request carries one of [`CREDENTIAL_KEYS`].
    Credentials,
    /// The sidecar is not `READY`, and the method needs a repository.
    NotConfigured,
}

impl Refusal {
    /// The check's name, as the refusal's log line gives it.
    pub fn check(self) -> &'static str {
        match self {
            Refusal::PeerUid => "peer-uid",
            Refusal::Method => "allowlist",
            Refusal::ContractVersion => "contract-version",
            Refusal::Credentials => "credentials",
            Refusal::NotConfigured => "phase",
        }
    }

    /// The status the caller is answered with.
    pub fn status(self) -> tonic::Status {
        match self {
            Refusal::PeerUid => {
                tonic::Status::permission_denied("atomicd: the caller is not the sidecar's user")
            }
            Refusal::Method => {
                tonic::Status::permission_denied("atomicd: the method is not served")
            }
            Refusal::ContractVersion => tonic::Status::failed_precondition(format!(
                "{VERSION_MISMATCH_PREFIX}atomicd serves contract version \
                 {CONTRACT_VERSION}; send {CONTRACT_VERSION_KEY}: {CONTRACT_VERSION}"
            )),
            Refusal::Credentials => tonic::Status::permission_denied(
                "atomicd: credentials are not accepted; the sidecar resolves its own",
            ),
            Refusal::NotConfigured => SetupError::new(Kind::NotConfigured, NOT_CONFIGURED).into(),
        }
    }
}

/// Whether a peer running as `peer_uid` is the sidecar's own user. Only the
/// UID is compared: across containers the PID can read as 0.
pub fn same_user(peer_uid: u32, own_uid: u32) -> bool {
    peer_uid == own_uid
}

/// The process's effective UID: the only caller [`CheckLayer`] lets in. Only
/// the program's edge calls it; the library takes the UID as an argument.
pub fn effective_uid() -> u32 {
    // SAFETY: geteuid(2) takes no arguments, cannot fail and touches no
    // memory of ours.
    unsafe { libc::geteuid() }
}

/// Runs the five checks, in order, on one call: the peer's UID
/// (`peer_uid` is `None` when the connection had no peer credentials), the
/// method `path`, the request's `headers`, and whether the sidecar is
/// `ready`.
pub fn check_call(
    peer_uid: Option<u32>,
    own_uid: u32,
    path: &str,
    headers: &http::HeaderMap,
    ready: bool,
) -> Result<(), Refusal> {
    match peer_uid {
        Some(peer_uid) if same_user(peer_uid, own_uid) => {}
        _ => return Err(Refusal::PeerUid),
    }
    if !ALLOWED_METHODS.contains(&path) {
        return Err(Refusal::Method);
    }
    if !UNVERSIONED_METHODS.contains(&path) && !speaks_the_contract(headers) {
        return Err(Refusal::ContractVersion);
    }
    if CREDENTIAL_KEYS.iter().any(|key| headers.contains_key(*key)) {
        return Err(Refusal::Credentials);
    }
    if !ready && !PHASELESS_METHODS.contains(&path) {
        return Err(Refusal::NotConfigured);
    }
    Ok(())
}

/// Exactly one contract version header, naming [`CONTRACT_VERSION`].
fn speaks_the_contract(headers: &http::HeaderMap) -> bool {
    let mut values = headers.get_all(CONTRACT_VERSION_KEY).iter();
    match (values.next(), values.next()) {
        (Some(value), None) => value.as_bytes() == CONTRACT_VERSION.as_bytes(),
        _ => false,
    }
}

/// Wraps a service in [`CheckCalls`].
#[derive(Debug, Clone)]
pub struct CheckLayer {
    own_uid: u32,
    setup: Arc<Setup>,
}

impl CheckLayer {
    /// Lets in only callers running as `own_uid`, which is the sidecar's own
    /// effective UID ([`effective_uid`]), and serves the repository methods
    /// only once `setup` is `READY`.
    pub fn new(own_uid: u32, setup: Arc<Setup>) -> Self {
        Self { own_uid, setup }
    }
}

impl<S> Layer<S> for CheckLayer {
    type Service = CheckCalls<S>;

    fn layer(&self, inner: S) -> Self::Service {
        CheckCalls {
            inner,
            own_uid: self.own_uid,
            setup: self.setup.clone(),
        }
    }
}

/// A service that answers a refused call itself, and passes every other call
/// to the service it wraps.
#[derive(Debug, Clone)]
pub struct CheckCalls<S> {
    inner: S,
    own_uid: u32,
    setup: Arc<Setup>,
}

impl<S, ReqBody, ResBody> Service<http::Request<ReqBody>> for CheckCalls<S>
where
    S: Service<http::Request<ReqBody>, Response = http::Response<ResBody>>,
    ResBody: Default,
{
    type Response = http::Response<ResBody>;
    type Error = S::Error;
    type Future = Either<S::Future, Ready<Result<Self::Response, Self::Error>>>;

    fn poll_ready(&mut self, cx: &mut Context<'_>) -> Poll<Result<(), Self::Error>> {
        self.inner.poll_ready(cx)
    }

    fn call(&mut self, request: http::Request<ReqBody>) -> Self::Future {
        let peer_uid = request
            .extensions()
            .get::<UdsConnectInfo>()
            .and_then(|info| info.peer_cred)
            .map(|cred| cred.uid());
        let path = request.uri().path();
        let ready = self.setup.is_ready();
        match check_call(peer_uid, self.own_uid, path, request.headers(), ready) {
            Ok(()) => Either::Left(self.inner.call(request)),
            Err(refusal) => {
                tracing::warn!(method = %path, check = refusal.check(), "refused");
                Either::Right(future::ready(Ok(refused(refusal))))
            }
        }
    }
}

/// A trailers-only gRPC response: the status rides in the headers, and the
/// body is empty.
fn refused<B: Default>(refusal: Refusal) -> http::Response<B> {
    let (parts, _) = refusal.status().into_http().into_parts();
    http::Response::from_parts(parts, B::default())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::convert::Infallible;
    use std::io::Write;
    use std::sync::atomic::{AtomicBool, Ordering};
    use std::sync::{Arc, Mutex};

    use tower::ServiceExt;

    const OWN: u32 = 1000;
    const STATUS: &str = "/atomic.RepositoryQueryService/Status";

    fn headers(pairs: &[(&'static str, &'static str)]) -> http::HeaderMap {
        let mut headers = http::HeaderMap::new();
        for (key, value) in pairs {
            headers.append(*key, value.parse().unwrap());
        }
        headers
    }

    fn versioned() -> http::HeaderMap {
        headers(&[(CONTRACT_VERSION_KEY, CONTRACT_VERSION)])
    }

    /// The checks for a sidecar that is `READY`, where the phase refuses
    /// nothing.
    fn check(
        peer_uid: Option<u32>,
        own_uid: u32,
        path: &str,
        headers: &http::HeaderMap,
    ) -> Result<(), Refusal> {
        check_call(peer_uid, own_uid, path, headers, true)
    }

    fn ready() -> Arc<Setup> {
        let root = std::path::PathBuf::from("/w/p");
        Arc::new(Setup::ready(
            root.clone(),
            Arc::new(libatomic::daemon::state::RepoHandle::new(root)),
        ))
    }

    #[test]
    fn before_ready_only_the_phaseless_methods_pass() {
        for method in ALLOWED_METHODS {
            let before = check_call(Some(OWN), OWN, method, &versioned(), false);
            if PHASELESS_METHODS.contains(&method) {
                assert_eq!(before, Ok(()), "{method}");
            } else {
                assert_eq!(before, Err(Refusal::NotConfigured), "{method}");
            }
            assert_eq!(
                check_call(Some(OWN), OWN, method, &versioned(), true),
                Ok(()),
                "{method}"
            );
        }
    }

    #[test]
    fn the_phase_is_checked_after_the_allowlist_version_and_credentials() {
        assert_eq!(
            check_call(
                Some(OWN),
                OWN,
                "/atomic.DaemonService/Shutdown",
                &versioned(),
                false
            ),
            Err(Refusal::Method)
        );
        assert_eq!(
            check_call(Some(OWN), OWN, STATUS, &http::HeaderMap::new(), false),
            Err(Refusal::ContractVersion)
        );
        let with = headers(&[
            (CONTRACT_VERSION_KEY, CONTRACT_VERSION),
            ("authorization", "secret"),
        ]);
        assert_eq!(
            check_call(Some(OWN), OWN, STATUS, &with, false),
            Err(Refusal::Credentials)
        );
    }

    #[test]
    fn not_configured_is_failed_precondition_with_its_prefix() {
        let status = Refusal::NotConfigured.status();
        assert_eq!(status.code(), tonic::Code::FailedPrecondition);
        assert_eq!(
            status.message(),
            format!("atomicd:NOT_CONFIGURED: {NOT_CONFIGURED}")
        );
    }

    #[test]
    fn the_same_uid_is_the_same_user() {
        assert!(same_user(1000, 1000));
    }

    #[test]
    fn a_different_uid_is_not_the_same_user() {
        assert!(!same_user(1001, 1000));
        assert!(!same_user(0, 1000));
    }

    #[test]
    fn a_peer_with_another_uid_or_no_credentials_is_refused() {
        assert_eq!(
            check(Some(OWN + 1), OWN, STATUS, &versioned()),
            Err(Refusal::PeerUid)
        );
        assert_eq!(
            check(None, OWN, STATUS, &versioned()),
            Err(Refusal::PeerUid)
        );
    }

    #[test]
    fn every_allowed_method_passes_with_the_version() {
        for method in ALLOWED_METHODS {
            assert_eq!(check(Some(OWN), OWN, method, &versioned()), Ok(()));
        }
    }

    #[test]
    fn a_method_off_the_allowlist_is_refused() {
        for method in [
            "/atomic.DaemonService/Shutdown",
            "/atomic.DaemonService/ListRepositories",
            "/atomic.DaemonService/RegisterRepository",
            "/atomic.MaintenanceService/CompactDatabase",
            "/atomic.SyncService/ManageRemotes",
            "/atomic.SyncService/PullChanges",
            "/atomic.SandboxService/OpenSandbox",
            "/atomic.ViewService/DeleteView",
            "/",
            "",
        ] {
            assert_eq!(
                check(Some(OWN), OWN, method, &versioned()),
                Err(Refusal::Method),
                "{method}"
            );
        }
    }

    #[test]
    fn the_uid_is_checked_before_the_method() {
        assert_eq!(
            check(
                Some(OWN + 1),
                OWN,
                "/atomic.DaemonService/Shutdown",
                &versioned()
            ),
            Err(Refusal::PeerUid)
        );
    }

    #[test]
    fn a_missing_or_other_version_is_refused() {
        for headers in [
            http::HeaderMap::new(),
            headers(&[(CONTRACT_VERSION_KEY, "1")]),
            headers(&[(CONTRACT_VERSION_KEY, "")]),
            headers(&[(CONTRACT_VERSION_KEY, "2 ")]),
            headers(&[(CONTRACT_VERSION_KEY, "2"), (CONTRACT_VERSION_KEY, "1")]),
        ] {
            assert_eq!(
                check(Some(OWN), OWN, STATUS, &headers),
                Err(Refusal::ContractVersion),
                "{headers:?}"
            );
        }
    }

    #[test]
    fn health_and_get_capabilities_need_no_version() {
        for method in UNVERSIONED_METHODS {
            assert_eq!(
                check(Some(OWN), OWN, method, &http::HeaderMap::new()),
                Ok(())
            );
        }
    }

    #[test]
    fn the_method_is_checked_before_the_version() {
        assert_eq!(
            check(
                Some(OWN),
                OWN,
                "/atomic.DaemonService/Shutdown",
                &http::HeaderMap::new()
            ),
            Err(Refusal::Method)
        );
    }

    #[test]
    fn credentials_are_refused_even_with_the_version() {
        for key in CREDENTIAL_KEYS {
            let mut with = versioned();
            with.insert(key, "secret".parse().unwrap());
            assert_eq!(
                check(Some(OWN), OWN, STATUS, &with),
                Err(Refusal::Credentials),
                "{key}"
            );
            // Health needs no version, and still takes no credentials.
            let mut health = http::HeaderMap::new();
            health.insert(key, "secret".parse().unwrap());
            assert_eq!(
                check(Some(OWN), OWN, HEALTH, &health),
                Err(Refusal::Credentials),
                "{key}"
            );
        }
    }

    #[test]
    fn the_version_is_checked_before_credentials() {
        let with = headers(&[("authorization", "secret")]);
        assert_eq!(
            check(Some(OWN), OWN, STATUS, &with),
            Err(Refusal::ContractVersion)
        );
    }

    #[test]
    fn refusals_answer_with_their_codes() {
        assert_eq!(
            Refusal::PeerUid.status().code(),
            tonic::Code::PermissionDenied
        );
        assert_eq!(
            Refusal::Method.status().code(),
            tonic::Code::PermissionDenied
        );
        assert_eq!(
            Refusal::Credentials.status().code(),
            tonic::Code::PermissionDenied
        );
        let version = Refusal::ContractVersion.status();
        assert_eq!(version.code(), tonic::Code::FailedPrecondition);
        assert!(
            version.message().starts_with(VERSION_MISMATCH_PREFIX),
            "{}",
            version.message()
        );
    }

    /// Collects what a tracing subscriber writes.
    #[derive(Clone, Default)]
    struct Captured(Arc<Mutex<Vec<u8>>>);

    impl Write for Captured {
        fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
            self.0.lock().unwrap().extend_from_slice(buf);
            Ok(buf.len())
        }

        fn flush(&mut self) -> std::io::Result<()> {
            Ok(())
        }
    }

    fn subscriber(captured: &Captured) -> impl tracing::Subscriber {
        let captured = captured.clone();
        tracing_subscriber::fmt()
            .with_writer(move || captured.clone())
            .with_ansi(false)
            .finish()
    }

    /// The UID tokio reports for this process's own end of a socket pair.
    async fn peer() -> UdsConnectInfo {
        let (ours, _theirs) = tokio::net::UnixStream::pair().unwrap();
        UdsConnectInfo {
            peer_addr: None,
            peer_cred: Some(ours.peer_cred().unwrap()),
        }
    }

    /// A handler that records whether it was reached.
    #[derive(Clone)]
    struct Recording {
        reached: Arc<AtomicBool>,
    }

    impl Service<http::Request<()>> for Recording {
        type Response = http::Response<String>;
        type Error = Infallible;
        type Future = Ready<Result<Self::Response, Infallible>>;

        fn poll_ready(&mut self, _: &mut Context<'_>) -> Poll<Result<(), Infallible>> {
            Poll::Ready(Ok(()))
        }

        fn call(&mut self, _: http::Request<()>) -> Self::Future {
            self.reached.store(true, Ordering::SeqCst);
            future::ready(Ok(http::Response::new(String::new())))
        }
    }

    fn handler(reached: Arc<AtomicBool>) -> Recording {
        Recording { reached }
    }

    fn grpc_code(response: &http::Response<String>) -> Option<String> {
        Some(
            response
                .headers()
                .get("grpc-status")?
                .to_str()
                .ok()?
                .to_owned(),
        )
    }

    const SECRET: &str = "Bearer not-for-the-logs";

    #[tokio::test]
    async fn a_refused_call_never_reaches_the_handler_and_is_logged_without_metadata() {
        let captured = Captured::default();
        // Made before the subscriber, so its own phase line is not captured.
        let setup = ready();
        let _guard = tracing::subscriber::set_default(subscriber(&captured));
        let reached = Arc::new(AtomicBool::new(false));

        let mut request = http::Request::builder()
            .uri(STATUS)
            .header(CONTRACT_VERSION_KEY, CONTRACT_VERSION)
            .header("authorization", SECRET)
            .body(())
            .unwrap();
        request.extensions_mut().insert(peer().await);
        let own = effective_uid();
        let response = CheckLayer::new(own, setup)
            .layer(handler(reached.clone()))
            .oneshot(request)
            .await
            .unwrap();

        assert!(!reached.load(Ordering::SeqCst), "the handler was reached");
        assert_eq!(
            grpc_code(&response),
            Some((tonic::Code::PermissionDenied as i32).to_string())
        );
        let text = captured.text();
        assert!(text.contains(&format!("method={STATUS}")), "{text}");
        assert!(text.contains("check=\"credentials\""), "{text}");
        assert!(!text.contains(SECRET), "{text}");
        assert!(!text.contains("not-for-the-logs"), "{text}");
        assert_eq!(text.lines().count(), 1, "{text}");
    }

    /// A method, its metadata, how far the sidecar's UID is from the peer's,
    /// and the check expected to refuse it.
    type RefusalCase = (
        &'static str,
        &'static [(&'static str, &'static str)],
        u32,
        &'static str,
    );

    #[tokio::test]
    async fn every_refusal_is_logged_with_its_method_and_check() {
        let shutdown = "/atomic.DaemonService/Shutdown";
        let cases: [RefusalCase; 4] = [
            (
                STATUS,
                &[(CONTRACT_VERSION_KEY, CONTRACT_VERSION)],
                1,
                "peer-uid",
            ),
            (
                shutdown,
                &[(CONTRACT_VERSION_KEY, CONTRACT_VERSION)],
                0,
                "allowlist",
            ),
            (
                STATUS,
                // Distinctive enough that finding it in the log means it was logged.
                &[(CONTRACT_VERSION_KEY, "1-not-for-the-logs")],
                0,
                "contract-version",
            ),
            (
                STATUS,
                &[
                    (CONTRACT_VERSION_KEY, CONTRACT_VERSION),
                    ("x-atomic-sandbox-token-bin", "c2VjcmV0"),
                ],
                0,
                "credentials",
            ),
        ];
        for (method, metadata, uid_offset, check) in cases {
            let captured = Captured::default();
            let setup = ready();
            let _guard = tracing::subscriber::set_default(subscriber(&captured));
            let mut builder = http::Request::builder().uri(method);
            for (key, value) in metadata {
                builder = builder.header(*key, *value);
            }
            let mut request = builder.body(()).unwrap();
            request.extensions_mut().insert(peer().await);
            let reached = Arc::new(AtomicBool::new(false));
            CheckLayer::new(effective_uid().wrapping_add(uid_offset), setup)
                .layer(handler(reached.clone()))
                .oneshot(request)
                .await
                .unwrap();

            assert!(!reached.load(Ordering::SeqCst), "{check}: handler reached");
            let text = captured.text();
            assert!(text.contains(&format!("method={method}")), "{text}");
            assert!(text.contains(&format!("check=\"{check}\"")), "{text}");
            for (_, value) in metadata {
                if *value != CONTRACT_VERSION {
                    assert!(!text.contains(value), "{text}");
                }
            }
            assert_eq!(text.lines().count(), 1, "{text}");
        }
    }

    #[tokio::test]
    async fn a_repository_call_before_ready_never_reaches_the_handler() {
        let captured = Captured::default();
        let setup = Arc::new(Setup::unconfigured(std::path::PathBuf::from("/w/p"), None));
        let _guard = tracing::subscriber::set_default(subscriber(&captured));
        let reached = Arc::new(AtomicBool::new(false));

        let mut request = http::Request::builder()
            .uri(STATUS)
            .header(CONTRACT_VERSION_KEY, CONTRACT_VERSION)
            .body(())
            .unwrap();
        request.extensions_mut().insert(peer().await);
        let response = CheckLayer::new(effective_uid(), setup)
            .layer(handler(reached.clone()))
            .oneshot(request)
            .await
            .unwrap();

        assert!(!reached.load(Ordering::SeqCst), "the handler was reached");
        assert_eq!(
            grpc_code(&response),
            Some((tonic::Code::FailedPrecondition as i32).to_string())
        );
        let text = captured.text();
        assert!(text.contains(&format!("method={STATUS}")), "{text}");
        assert!(text.contains("check=\"phase\""), "{text}");
        assert_eq!(text.lines().count(), 1, "{text}");
    }

    #[tokio::test]
    async fn a_call_without_peer_credentials_is_refused() {
        let reached = Arc::new(AtomicBool::new(false));
        let request = http::Request::builder()
            .uri(STATUS)
            .header(CONTRACT_VERSION_KEY, CONTRACT_VERSION)
            .body(())
            .unwrap();
        let response = CheckLayer::new(effective_uid(), ready())
            .layer(handler(reached.clone()))
            .oneshot(request)
            .await
            .unwrap();
        assert!(!reached.load(Ordering::SeqCst), "the handler was reached");
        assert_eq!(
            grpc_code(&response),
            Some((tonic::Code::PermissionDenied as i32).to_string())
        );
    }

    #[tokio::test]
    async fn a_call_that_passes_reaches_the_handler() {
        let reached = Arc::new(AtomicBool::new(false));
        let mut request = http::Request::builder()
            .uri(STATUS)
            .header(CONTRACT_VERSION_KEY, CONTRACT_VERSION)
            .body(())
            .unwrap();
        request.extensions_mut().insert(peer().await);
        let response = CheckLayer::new(effective_uid(), ready())
            .layer(handler(reached.clone()))
            .oneshot(request)
            .await
            .unwrap();
        assert!(
            reached.load(Ordering::SeqCst),
            "the handler was not reached"
        );
        assert_eq!(grpc_code(&response), None);
    }

    impl Captured {
        fn text(&self) -> String {
            String::from_utf8(self.0.lock().unwrap().clone()).unwrap()
        }
    }
}
