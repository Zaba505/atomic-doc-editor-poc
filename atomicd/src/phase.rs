//! The sidecar's phase: `UNCONFIGURED`, `CLONING` or `READY`
//! (docs/sidecar.md SD17, §12.3).
//!
//! [`Setup`] holds the phase, the choice, the last failure and the progress
//! behind one mutex (§12.6). The setup service reads and changes it, and the
//! check layer reads it to refuse every repository method before `READY`
//! (§3.4, check 6). No lock is ever held across I/O: every method here takes
//! the lock, reads or writes a few fields, and lets it go.
//!
//! Every change of phase is logged with the phase it moved to and, for a
//! failure, the reason; never a slug, a URL, a path or a message (§12.10).

use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, MutexGuard};

use libatomic::daemon::state::RepoHandle;

use crate::setup::proto::{Choice, Failure, Phase, Progress, Reason, SetupState};

/// The phase and what goes with it, shared by the setup service and the check
/// layer.
pub struct Setup {
    working_copy: PathBuf,
    inner: Mutex<Inner>,
}

struct Inner {
    phase: Phase,
    choice: Option<Choice>,
    last_failure: Option<Failure>,
    progress: Option<Progress>,
    repository: Option<Arc<RepoHandle>>,
}

impl std::fmt::Debug for Setup {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Setup")
            .field("working_copy", &self.working_copy)
            .field("phase", &self.phase())
            .finish_non_exhaustive()
    }
}

/// Why [`Setup::begin_clone`] refused to start a clone.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Busy {
    /// A clone is already running.
    Cloning,
    /// The working copy exists and is registered.
    Ready,
}

impl Setup {
    /// A sidecar with no working copy yet at `working_copy`. `last_failure`
    /// is what startup found, such as an interrupted clone's leftovers.
    pub fn unconfigured(working_copy: PathBuf, last_failure: Option<Failure>) -> Self {
        if let Some(failure) = &last_failure {
            tracing::info!(
                phase = Phase::Unconfigured.as_str_name(),
                reason = reason_name(failure.reason),
                "phase"
            );
        } else {
            tracing::info!(phase = Phase::Unconfigured.as_str_name(), "phase");
        }
        Self::with(
            working_copy,
            Inner {
                phase: Phase::Unconfigured,
                choice: None,
                last_failure,
                progress: None,
                repository: None,
            },
        )
    }

    /// A sidecar whose working copy at `working_copy` is registered as
    /// `repository`.
    pub fn ready(working_copy: PathBuf, repository: Arc<RepoHandle>) -> Self {
        tracing::info!(phase = Phase::Ready.as_str_name(), "phase");
        Self::with(
            working_copy,
            Inner {
                phase: Phase::Ready,
                choice: None,
                last_failure: None,
                progress: None,
                repository: Some(repository),
            },
        )
    }

    fn with(working_copy: PathBuf, inner: Inner) -> Self {
        Self {
            working_copy,
            inner: Mutex::new(inner),
        }
    }

    fn lock(&self) -> MutexGuard<'_, Inner> {
        // A panic while the lock is held leaves fields that are each still
        // valid on their own, so a poisoned lock is still used.
        self.inner
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    /// The canonical path of the working copy, whether or not it exists yet.
    pub fn working_copy(&self) -> &Path {
        &self.working_copy
    }

    /// The current phase.
    pub fn phase(&self) -> Phase {
        self.lock().phase
    }

    /// Whether the working copy is registered and the repository methods are
    /// served.
    pub fn is_ready(&self) -> bool {
        self.phase() == Phase::Ready
    }

    /// The registered repository, once `READY`.
    pub fn repository(&self) -> Option<Arc<RepoHandle>> {
        self.lock().repository.clone()
    }

    /// Moves `UNCONFIGURED` to `CLONING`, recording `choice` and clearing the
    /// last failure, as one compare and set (§12.6). Exactly one of any
    /// number of concurrent callers gets `Ok`.
    pub fn begin_clone(&self, choice: Choice) -> Result<(), Busy> {
        let mut inner = self.lock();
        match inner.phase {
            Phase::Cloning => return Err(Busy::Cloning),
            Phase::Ready => return Err(Busy::Ready),
            Phase::Unconfigured | Phase::Unspecified => {}
        }
        inner.phase = Phase::Cloning;
        inner.choice = Some(choice);
        inner.last_failure = None;
        inner.progress = Some(Progress::default());
        drop(inner);
        tracing::info!(phase = Phase::Cloning.as_str_name(), "phase");
        Ok(())
    }

    /// Records a clone's progress. Ignored outside `CLONING`, so a late report
    /// can't put progress on a finished clone.
    pub fn report_progress(&self, progress: Progress) {
        let mut inner = self.lock();
        if inner.phase == Phase::Cloning {
            inner.progress = Some(progress);
        }
    }

    /// Moves `CLONING` to `READY` once the clone's working copy is registered
    /// as `repository`.
    pub fn finish_ready(&self, repository: Arc<RepoHandle>) {
        let mut inner = self.lock();
        inner.phase = Phase::Ready;
        inner.progress = None;
        inner.last_failure = None;
        inner.repository = Some(repository);
        drop(inner);
        tracing::info!(phase = Phase::Ready.as_str_name(), "phase");
    }

    /// Moves `CLONING` back to `UNCONFIGURED`, saying why in `failure`. The
    /// clone's leftovers are already removed.
    pub fn finish_failed(&self, failure: Failure) {
        let reason = failure.reason;
        let mut inner = self.lock();
        inner.phase = Phase::Unconfigured;
        inner.choice = None;
        inner.progress = None;
        inner.last_failure = Some(failure);
        drop(inner);
        tracing::info!(
            phase = Phase::Unconfigured.as_str_name(),
            reason = reason_name(reason),
            "phase"
        );
    }

    /// The state as GetSetupState reports it, before a `READY` sidecar adds
    /// the choice it reads from the working copy.
    pub fn state(&self) -> SetupState {
        let inner = self.lock();
        let cloning = inner.phase == Phase::Cloning;
        SetupState {
            phase: inner.phase as i32,
            working_copy: self.working_copy.to_string_lossy().into_owned(),
            choice: if cloning { inner.choice.clone() } else { None },
            last_failure: inner.last_failure.clone(),
            progress: if cloning {
                inner.progress.clone()
            } else {
                None
            },
        }
    }
}

/// A failure's reason by name, for the logs.
pub fn reason_name(reason: i32) -> &'static str {
    Reason::try_from(reason)
        .unwrap_or(Reason::Unspecified)
        .as_str_name()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn choice() -> Choice {
        Choice {
            workspace: "docs".into(),
            project: "handbook".into(),
            view: "main".into(),
            project_url: String::new(),
        }
    }

    fn failure(reason: Reason) -> Failure {
        Failure {
            reason: reason as i32,
            message: "it failed".into(),
        }
    }

    #[test]
    fn an_unconfigured_sidecar_reports_its_last_failure_and_nothing_else() {
        let setup = Setup::unconfigured(PathBuf::from("/w/p"), Some(failure(Reason::Interrupted)));
        assert_eq!(setup.phase(), Phase::Unconfigured);
        assert!(!setup.is_ready());
        assert!(setup.repository().is_none());
        let state = setup.state();
        assert_eq!(state.phase, Phase::Unconfigured as i32);
        assert_eq!(state.working_copy, "/w/p");
        assert_eq!(state.last_failure, Some(failure(Reason::Interrupted)));
        assert!(state.choice.is_none());
        assert!(state.progress.is_none());
    }

    #[test]
    fn begin_clone_records_the_choice_and_clears_the_last_failure() {
        let setup = Setup::unconfigured(PathBuf::from("/w/p"), Some(failure(Reason::Timeout)));
        setup.begin_clone(choice()).unwrap();
        let state = setup.state();
        assert_eq!(state.phase, Phase::Cloning as i32);
        assert_eq!(state.choice, Some(choice()));
        assert!(state.last_failure.is_none());
        assert_eq!(state.progress, Some(Progress::default()));
    }

    #[test]
    fn begin_clone_is_refused_while_cloning_or_ready() {
        let setup = Setup::unconfigured(PathBuf::from("/w/p"), None);
        setup.begin_clone(choice()).unwrap();
        assert_eq!(setup.begin_clone(choice()), Err(Busy::Cloning));

        let ready = Setup::ready(
            PathBuf::from("/w/p"),
            Arc::new(RepoHandle::new(PathBuf::from("/w/p"))),
        );
        assert_eq!(ready.begin_clone(choice()), Err(Busy::Ready));
        assert!(ready.is_ready());
    }

    #[test]
    fn progress_is_kept_only_while_cloning() {
        let setup = Setup::unconfigured(PathBuf::from("/w/p"), None);
        let progress = Progress {
            step: "fetching".into(),
            changes_done: 1,
            changes_total: 3,
        };
        setup.report_progress(progress.clone());
        assert!(setup.state().progress.is_none());

        setup.begin_clone(choice()).unwrap();
        setup.report_progress(progress.clone());
        assert_eq!(setup.state().progress, Some(progress.clone()));

        setup.finish_failed(failure(Reason::Clone));
        setup.report_progress(progress);
        let state = setup.state();
        assert_eq!(state.phase, Phase::Unconfigured as i32);
        assert!(state.progress.is_none());
        assert!(state.choice.is_none());
        assert_eq!(state.last_failure, Some(failure(Reason::Clone)));
    }

    #[test]
    fn finish_ready_registers_the_repository() {
        let setup = Setup::unconfigured(PathBuf::from("/w/p"), None);
        setup.begin_clone(choice()).unwrap();
        setup.finish_ready(Arc::new(RepoHandle::new(PathBuf::from("/w/p"))));
        assert!(setup.is_ready());
        assert_eq!(setup.repository().unwrap().root, PathBuf::from("/w/p"));
        let state = setup.state();
        assert!(state.progress.is_none());
        assert!(state.last_failure.is_none());
    }
}
