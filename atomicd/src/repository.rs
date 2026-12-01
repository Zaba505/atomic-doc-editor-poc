//! The guard [`HostView`](crate::view::HostView) and
//! [`HostSync`](crate::sync::HostSync) put in front of every handler, and
//! [`HostQuery`](crate::query::HostQuery) in front of `GetChange`
//! (docs/sidecar.md SD2, W8, B2).
//!
//! ViewImpl's and SyncImpl's handlers, and QueryImpl's `GetChange`, `unwrap()`
//! the request's `repository`, so a request without one panics the handler.
//! The panic layer would turn that into `INTERNAL`; this guard answers
//! `INVALID_ARGUMENT` first, which tells the caller what it did wrong.

use libatomic::daemon::state::domain_status;
use libatomic::proto::{ErrorCode, RepositoryRef};
use tonic::Status;

/// The text of the `INVALID_ARGUMENT` a request without a `repository` gets.
/// The status's message is `atomic:INVALID_ARGUMENT: ` followed by it.
pub const REPOSITORY_REQUIRED: &str = "repository is required";

/// Refuses a request whose `repository` is unset.
pub fn require_repository(repository: Option<&RepositoryRef>) -> Result<(), Status> {
    match repository {
        Some(_) => Ok(()),
        None => Err(domain_status(
            ErrorCode::InvalidArgument,
            REPOSITORY_REQUIRED,
        )),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_missing_repository_is_invalid_argument() {
        let status = require_repository(None).unwrap_err();
        assert_eq!(status.code(), tonic::Code::InvalidArgument);
        assert_eq!(
            status.message(),
            "atomic:INVALID_ARGUMENT: repository is required"
        );
    }

    #[test]
    fn a_present_repository_passes() {
        assert!(require_repository(Some(&RepositoryRef::default())).is_ok());
    }
}
