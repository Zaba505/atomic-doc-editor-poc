//! Running a clone in a task the sidecar owns (docs/sidecar.md §12.5).
//!
//! StartClone only moves the phase to `CLONING` and returns. [`Clones`]
//! then runs the rest in a task of its own, so a caller that disconnects or
//! whose deadline passes does not stop it:
//!
//! 1. write the marker `<parent>/.<name>.atomicd-clone`, recording whether
//!    the path already existed as an empty directory;
//! 2. run the [`Cloner`], bounded by the clone timeout and cancelled by a
//!    shutdown, then wait for any work it left running on the blocking pool
//!    ([`Detached`]);
//! 3. on success, check that the path is a working copy's root, register it
//!    with [`register`], the function startup uses, remove the marker, and
//!    only then move the phase to `READY`;
//! 4. on a failure, the timeout or a shutdown, remove what the clone made
//!    (the path, or only its entries when the directory existed before,
//!    never following a symbolic link out of it), remove the marker, and move
//!    the phase back to `UNCONFIGURED` with the reason.
//!
//! The clone itself sits behind the [`Cloner`] seam. The sidecar's cloner is
//! [`crate::host_clone::HostClone`], a port of the CLI's clone; tests put
//! fakes there.

use std::fmt;
use std::future::Future;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use atomic_repository::Repository;
use libatomic::daemon::state::{DaemonState, RepoHandle};
use tokio::sync::watch;
use tokio::task::JoinHandle;
use tokio::time::Instant;

use crate::phase::{Busy, Setup};
use crate::setup::proto::{Choice, Failure, Progress, Reason, SetupState};

/// The end of the marker's name: `<parent>/.<name>` followed by this.
pub const MARKER_SUFFIX: &str = ".atomicd-clone";

/// What the marker holds when the path was an empty directory before the
/// clone, which cleanup then keeps.
pub const MARKER_EXISTED: &str = "existed=true\n";

/// What the marker holds when the clone made the path, which cleanup then
/// removes.
pub const MARKER_CREATED: &str = "existed=false\n";

/// The message a clone stopped by a shutdown fails with.
pub const INTERRUPTED: &str = "atomicd stopped during the clone";

/// Where the marker for a working copy at `path` goes: beside it, in its
/// parent. `None` for a path with no parent or no final name.
pub fn marker_path(path: &Path) -> Option<PathBuf> {
    let parent = path.parent()?;
    let name = path.file_name()?;
    let mut marker = std::ffi::OsString::from(".");
    marker.push(name);
    marker.push(MARKER_SUFFIX);
    Some(parent.join(marker))
}

/// Writes the marker, recording whether the path `existed` before the clone.
///
/// The marker is created, never overwritten: anything already at its path,
/// a symbolic link included, fails with [`io::ErrorKind::AlreadyExists`] and
/// is left alone, so the write can't reach a file a link points at, and a
/// marker an earlier clone left keeps saying what that clone made.
pub fn write_marker(marker: &Path, existed: bool) -> io::Result<()> {
    use std::io::Write as _;
    let mut file = std::fs::OpenOptions::new()
        .write(true)
        .create_new(true)
        .open(marker)?;
    file.write_all(if existed {
        MARKER_EXISTED.as_bytes()
    } else {
        MARKER_CREATED.as_bytes()
    })
}

/// Whether the marker says the path existed before the clone. A marker that
/// says anything else is read as "existed", the reading under which cleanup
/// removes the least: the directory's entries, never the directory.
pub fn read_marker(marker: &Path) -> io::Result<bool> {
    let text = std::fs::read_to_string(marker)?;
    Ok(text != MARKER_CREATED)
}

/// Removes what a clone made at `path`: the path itself when the clone made
/// it, or only its entries when it `existed` before. Nothing is followed out
/// of the path: a symbolic link inside it is removed, never its target, and a
/// path that is itself a symbolic link has its link removed or, when it
/// existed, is left alone.
pub fn remove_leftovers(path: &Path, existed: bool) -> io::Result<()> {
    let metadata = match std::fs::symlink_metadata(path) {
        Ok(metadata) => metadata,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(()),
        Err(error) => return Err(error),
    };
    if !existed {
        // remove_dir_all removes a symbolic link itself, never its target.
        return if metadata.is_dir() {
            std::fs::remove_dir_all(path)
        } else {
            std::fs::remove_file(path)
        };
    }
    if !metadata.is_dir() {
        // The directory that existed is gone or was replaced by something
        // the clone did not make; leave it.
        return Ok(());
    }
    for entry in std::fs::read_dir(path)? {
        let entry = entry?;
        let entry_path = entry.path();
        if entry.file_type()?.is_dir() {
            std::fs::remove_dir_all(&entry_path)?;
        } else {
            std::fs::remove_file(&entry_path)?;
        }
    }
    Ok(())
}

/// Checks that `path` is the root of an Atomic working copy, not a directory
/// inside one, and returns the root's canonical path. The message says what
/// is wrong, without the path.
pub fn working_copy_root(path: &Path) -> Result<PathBuf, String> {
    let canonical = path.canonicalize().map_err(|error| error.to_string())?;
    let found = Repository::find_root(&canonical).map_err(|error| error.to_string())?;
    let found = found.canonicalize().unwrap_or(found);
    if found != canonical {
        return Err("it is inside a working copy, not its root".to_owned());
    }
    Ok(canonical)
}

/// Registers the working copy at `root` (docs/sidecar.md SD3). Startup and a
/// finished clone both register through here.
pub fn register(state: &DaemonState, root: PathBuf) -> Arc<RepoHandle> {
    state.register(root)
}

/// A shutdown signal a clone watches. It reads as cancelled once the sidecar
/// is stopping, or once the sidecar is gone.
#[derive(Debug, Clone)]
pub struct Cancel(watch::Receiver<bool>);

impl Cancel {
    /// A signal, and the sender that raises it by sending `true`.
    pub fn new() -> (watch::Sender<bool>, Cancel) {
        let (sender, receiver) = watch::channel(false);
        (sender, Cancel(receiver))
    }

    /// Whether the clone should stop now.
    pub fn is_cancelled(&self) -> bool {
        *self.0.borrow() || self.0.has_changed().is_err()
    }

    /// Completes once the clone should stop.
    pub async fn cancelled(&mut self) {
        let _ = self.0.wait_for(|cancelled| *cancelled).await;
    }
}

/// Where a [`Cloner`] reports how far it has got (docs/sidecar.md §12.5,
/// Progress). GetSetupState shows the last report while the phase is
/// `CLONING`.
#[derive(Debug, Clone)]
pub struct ProgressReporter {
    setup: Arc<Setup>,
}

impl ProgressReporter {
    /// Reports the current `step` (`connecting`, `fetching`, `saving`,
    /// `applying`, `materializing` or `configuring`) and the change counts.
    pub fn report(&self, step: &str, changes_done: u64, changes_total: u64) {
        self.setup.report_progress(Progress {
            step: step.to_owned(),
            changes_done,
            changes_total,
        });
    }
}

/// Work a [`Cloner`] runs outside its own future, such as a step on the
/// blocking pool, which dropping the future at the deadline or at a shutdown
/// does not stop. The task waits for all of it to finish before it removes
/// what the clone made, or registers it, so nothing is still writing into the
/// path when it does.
#[derive(Debug, Clone, Default)]
pub struct Detached(Arc<tokio::sync::RwLock<()>>);

impl Detached {
    /// A guard to hold for as long as the detached work runs: move it into
    /// the work, and drop it when the work is done.
    pub async fn enter(&self) -> tokio::sync::OwnedRwLockReadGuard<()> {
        self.0.clone().read_owned().await
    }

    /// Completes once every guard [`Detached::enter`] handed out is dropped.
    async fn settled(&self) {
        drop(self.0.write().await);
    }
}

/// One clone, as a [`Cloner`] is asked to make it.
#[derive(Debug)]
pub struct CloneJob {
    /// The workspace, project and view to clone. The slugs and the view name
    /// have passed §12.10's checks.
    pub choice: Choice,
    /// Where the working copy goes: missing, or an empty directory.
    pub path: PathBuf,
    /// When the whole clone must be done. The task stops waiting then, and a
    /// cloner can bound its own requests by it.
    pub deadline: Instant,
    /// Raised when the sidecar is stopping.
    pub cancel: Cancel,
    /// Where progress is reported.
    pub progress: ProgressReporter,
    /// What the cloner runs outside its future registers here.
    pub detached: Detached,
}

/// Why a clone failed: a reason from §12.2's table and atomicd's own sentence
/// about it. The sentence reaches the caller as `last_failure.message`, so it
/// must already be redacted (§12.10); it is never logged.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CloneFailure {
    /// Why, as GetSetupState reports it.
    pub reason: Reason,
    /// What happened, for the user.
    pub message: String,
}

impl CloneFailure {
    /// A failure for `reason`, saying `message`.
    pub fn new(reason: Reason, message: impl Into<String>) -> Self {
        Self {
            reason,
            message: message.into(),
        }
    }
}

impl fmt::Display for CloneFailure {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}: {}", self.reason.as_str_name(), self.message)
    }
}

/// Makes a working copy at `job.path` from the remote project `job.choice`
/// names (docs/sidecar.md §12.5). The task around it writes and removes the
/// marker, enforces the deadline, cleans up after a failure and registers the
/// result; the cloner only makes the working copy, creating the path or
/// filling the empty directory there.
#[tonic::async_trait]
pub trait Cloner: Send + Sync {
    /// Makes the working copy, or says why it could not.
    async fn clone_working_copy(&self, job: CloneJob) -> Result<(), CloneFailure>;
}

/// Starts clones and owns their task.
pub struct Clones {
    setup: Arc<Setup>,
    state: Arc<DaemonState>,
    cloner: Arc<dyn Cloner>,
    timeout: Duration,
    cancel: Cancel,
    task: Mutex<Option<JoinHandle<()>>>,
}

impl Clones {
    /// Clones into `setup`'s working copy with `cloner`, bounding each clone
    /// at `timeout`, registering the result with `state`, and stopping when
    /// `cancel` is raised.
    pub fn new(
        setup: Arc<Setup>,
        state: Arc<DaemonState>,
        cloner: Arc<dyn Cloner>,
        timeout: Duration,
        cancel: Cancel,
    ) -> Self {
        Self {
            setup,
            state,
            cloner,
            timeout,
            cancel,
            task: Mutex::new(None),
        }
    }

    /// Moves the phase from `UNCONFIGURED` to `CLONING`, starts the clone in
    /// its own task, and returns the state as it was at that move. Call it
    /// inside a Tokio runtime. Of any number of concurrent calls, exactly one
    /// starts a clone.
    pub fn start(&self, choice: Choice) -> Result<SetupState, Busy> {
        // Held from the phase change until the task is in its slot, so a
        // clone that finishes at once can't let a retry install its task
        // first and then have it overwritten here.
        let mut slot = self.task.lock().unwrap_or_else(|p| p.into_inner());
        self.setup.begin_clone(choice.clone())?;
        let state = self.setup.state();
        let task = tokio::spawn(run(
            self.setup.clone(),
            self.state.clone(),
            self.cloner.clone(),
            self.timeout,
            self.cancel.clone(),
            choice,
        ));
        // A previous clone's task has finished: the phase was UNCONFIGURED,
        // which it sets as its last step.
        *slot = Some(task);
        Ok(state)
    }

    /// Waits for the clone in progress, if any, to finish, including its
    /// cleanup. Raise the cancel signal first to stop it rather than wait it
    /// out.
    pub async fn wait(&self) {
        let task = self.task.lock().unwrap_or_else(|p| p.into_inner()).take();
        if let Some(task) = task {
            if task.await.is_err() {
                tracing::error!("the clone's task panicked");
            }
        }
    }
}

/// Runs `work` on the blocking pool, turning a panic into an error.
async fn blocking<T, F>(work: F) -> io::Result<T>
where
    F: FnOnce() -> io::Result<T> + Send + 'static,
    T: Send + 'static,
{
    tokio::task::spawn_blocking(work)
        .await
        .unwrap_or_else(|_| Err(io::Error::other("a blocking step panicked")))
}

/// The clone's task.
async fn run(
    setup: Arc<Setup>,
    state: Arc<DaemonState>,
    cloner: Arc<dyn Cloner>,
    timeout: Duration,
    cancel: Cancel,
    choice: Choice,
) {
    let deadline = Instant::now() + timeout;
    let path = setup.working_copy().to_path_buf();
    let Some(marker) = marker_path(&path) else {
        // bind refuses such a path, so this is unreachable in practice.
        setup.finish_failed(failure(
            Reason::Clone,
            "the working copy's path has no parent",
        ));
        return;
    };

    // 1. The marker, before the cloner touches anything.
    let existed = {
        let (path, marker) = (path.clone(), marker.clone());
        blocking(move || {
            let existed = std::fs::symlink_metadata(&path).is_ok();
            write_marker(&marker, existed)?;
            Ok(existed)
        })
        .await
    };
    let existed = match existed {
        Ok(existed) => existed,
        // Nothing was made, so there is nothing to clean up; and a marker
        // already there is not this clone's to remove.
        Err(error) if error.kind() == io::ErrorKind::AlreadyExists => {
            setup.finish_failed(failure(
                Reason::Clone,
                "an earlier clone's marker is still beside the working copy; restart \
                 atomicd to remove what that clone left",
            ));
            return;
        }
        Err(_) => {
            setup.finish_failed(failure(
                Reason::Clone,
                "the clone marker could not be written beside the working copy",
            ));
            return;
        }
    };

    // 2. The cloner, bounded by the deadline and stopped by a shutdown. What
    // it left running on the blocking pool finishes before anything below
    // touches the path.
    let detached = Detached::default();
    let job = CloneJob {
        choice,
        path: path.clone(),
        deadline,
        cancel: cancel.clone(),
        progress: ProgressReporter {
            setup: setup.clone(),
        },
        detached: detached.clone(),
    };
    let outcome = bounded(cloner.clone_working_copy(job), deadline, timeout, cancel).await;
    detached.settled().await;

    // 3. Register a finished clone.
    let failure: Failure = match outcome {
        Ok(()) => {
            let checked = {
                let path = path.clone();
                blocking(move || working_copy_root(&path).map_err(io::Error::other)).await
            };
            match checked {
                Ok(root) => {
                    // The marker goes before READY: a marker left beside a
                    // working copy would make the next start remove it.
                    let unmarked = {
                        let marker = marker.clone();
                        blocking(move || remove_marker(&marker)).await
                    };
                    if unmarked.is_ok() {
                        let repository = register(&state, root);
                        setup.finish_ready(repository);
                        return;
                    }
                    failure(
                        Reason::Clone,
                        "the clone marker could not be removed after the clone",
                    )
                }
                Err(_) => failure(
                    Reason::Clone,
                    "the clone finished without leaving a working copy at the path",
                ),
            }
        }
        Err(failure) => failure.into(),
    };

    // 4. Clean up after a failure, a timeout or a shutdown.
    let cleaned = blocking(move || {
        remove_leftovers(&path, existed)?;
        remove_marker(&marker)
    })
    .await;
    if cleaned.is_err() {
        // The marker stays when the leftovers do, so the next start removes
        // them.
        tracing::warn!("the clone's leftovers could not all be removed");
    }
    setup.finish_failed(failure);
}

/// Runs `clone` until it finishes, `deadline` passes or `cancel` is raised,
/// whichever comes first. A clone stopped early is dropped, which cancels it.
async fn bounded<F>(
    clone: F,
    deadline: Instant,
    timeout: Duration,
    mut cancel: Cancel,
) -> Result<(), CloneFailure>
where
    F: Future<Output = Result<(), CloneFailure>>,
{
    tokio::select! {
        biased;
        () = cancel.cancelled() => Err(CloneFailure::new(Reason::Interrupted, INTERRUPTED)),
        () = tokio::time::sleep_until(deadline) => Err(CloneFailure::new(
            Reason::Timeout,
            format!("the clone took longer than {} s", timeout.as_secs()),
        )),
        outcome = clone => outcome,
    }
}

fn remove_marker(marker: &Path) -> io::Result<()> {
    match std::fs::remove_file(marker) {
        Err(error) if error.kind() != io::ErrorKind::NotFound => Err(error),
        _ => Ok(()),
    }
}

fn failure(reason: Reason, message: &str) -> Failure {
    Failure {
        reason: reason as i32,
        message: message.to_owned(),
    }
}

impl From<CloneFailure> for Failure {
    fn from(failure: CloneFailure) -> Self {
        Failure {
            reason: failure.reason as i32,
            message: failure.message,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::symlink;
    use tempfile::TempDir;

    #[test]
    fn the_marker_sits_beside_the_path() {
        assert_eq!(
            marker_path(Path::new("/workspace/project")),
            Some(PathBuf::from("/workspace/.project.atomicd-clone"))
        );
        assert_eq!(marker_path(Path::new("/")), None);
    }

    #[test]
    fn the_marker_records_whether_the_path_existed() {
        let dir = TempDir::new().unwrap();
        let marker = dir.path().join(".p.atomicd-clone");
        write_marker(&marker, true).unwrap();
        assert!(read_marker(&marker).unwrap());
        std::fs::remove_file(&marker).unwrap();
        write_marker(&marker, false).unwrap();
        assert!(!read_marker(&marker).unwrap());
        // Anything unexpected reads as "existed", which removes the least.
        std::fs::write(&marker, "garbage").unwrap();
        assert!(read_marker(&marker).unwrap());
    }

    #[test]
    fn a_marker_is_never_written_over_anything_or_through_a_link() {
        let dir = TempDir::new().unwrap();
        let marker = dir.path().join(".p.atomicd-clone");

        // An earlier clone's marker keeps what it says.
        write_marker(&marker, false).unwrap();
        let error = write_marker(&marker, true).unwrap_err();
        assert_eq!(error.kind(), io::ErrorKind::AlreadyExists);
        assert!(!read_marker(&marker).unwrap());

        // A link at the marker's path is not followed.
        std::fs::remove_file(&marker).unwrap();
        let target = dir.path().join("unrelated");
        std::fs::write(&target, "unrelated").unwrap();
        symlink(&target, &marker).unwrap();
        let error = write_marker(&marker, true).unwrap_err();
        assert_eq!(error.kind(), io::ErrorKind::AlreadyExists);
        assert_eq!(std::fs::read_to_string(&target).unwrap(), "unrelated");
    }

    /// A directory outside the path, with a file in it, that cleanup must
    /// never reach.
    fn outside(dir: &TempDir) -> PathBuf {
        let outside = dir.path().join("outside");
        std::fs::create_dir(&outside).unwrap();
        std::fs::write(outside.join("keep"), "keep").unwrap();
        outside
    }

    fn fill(path: &Path, outside: &Path) {
        std::fs::write(path.join("file"), "x").unwrap();
        std::fs::create_dir_all(path.join("nested/deeper")).unwrap();
        std::fs::write(path.join("nested/deeper/file"), "x").unwrap();
        symlink(outside, path.join("link-to-dir")).unwrap();
        symlink(outside.join("keep"), path.join("nested/link-to-file")).unwrap();
    }

    #[test]
    fn a_path_the_clone_made_is_removed_without_following_links() {
        let dir = TempDir::new().unwrap();
        let outside = outside(&dir);
        let path = dir.path().join("project");
        std::fs::create_dir(&path).unwrap();
        fill(&path, &outside);

        remove_leftovers(&path, false).unwrap();

        assert!(std::fs::symlink_metadata(&path).is_err());
        assert_eq!(
            std::fs::read_to_string(outside.join("keep")).unwrap(),
            "keep"
        );
    }

    #[test]
    fn a_directory_that_existed_keeps_itself_and_loses_its_entries() {
        let dir = TempDir::new().unwrap();
        let outside = outside(&dir);
        let path = dir.path().join("project");
        std::fs::create_dir(&path).unwrap();
        fill(&path, &outside);

        remove_leftovers(&path, true).unwrap();

        assert!(path.is_dir());
        assert_eq!(std::fs::read_dir(&path).unwrap().count(), 0);
        assert_eq!(
            std::fs::read_to_string(outside.join("keep")).unwrap(),
            "keep"
        );
    }

    #[test]
    fn a_path_that_is_a_link_is_never_followed() {
        let dir = TempDir::new().unwrap();
        let outside = outside(&dir);
        let path = dir.path().join("project");
        symlink(&outside, &path).unwrap();

        // Existed: the link is not a directory the clone could have filled.
        remove_leftovers(&path, true).unwrap();
        assert!(std::fs::symlink_metadata(&path).is_ok());
        // Made by the clone: the link goes, its target stays.
        remove_leftovers(&path, false).unwrap();
        assert!(std::fs::symlink_metadata(&path).is_err());
        assert_eq!(
            std::fs::read_to_string(outside.join("keep")).unwrap(),
            "keep"
        );
    }

    #[test]
    fn nothing_at_the_path_is_nothing_to_remove() {
        let dir = TempDir::new().unwrap();
        remove_leftovers(&dir.path().join("missing"), false).unwrap();
        remove_leftovers(&dir.path().join("missing"), true).unwrap();
    }

    #[tokio::test]
    async fn settling_waits_for_every_guard() {
        let detached = Detached::default();
        let guard = detached.enter().await;
        let settling = tokio::spawn({
            let detached = detached.clone();
            async move { detached.settled().await }
        });
        tokio::task::yield_now().await;
        // It can't finish while a guard is held.
        assert!(!settling.is_finished());
        drop(guard);
        settling.await.unwrap();
    }

    #[tokio::test]
    async fn a_dropped_sender_reads_as_cancelled() {
        let (raise, mut cancel) = Cancel::new();
        assert!(!cancel.is_cancelled());
        drop(raise);
        assert!(cancel.is_cancelled());
        cancel.cancelled().await;
    }
}
