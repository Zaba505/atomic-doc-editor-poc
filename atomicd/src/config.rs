//! The command line and its environment (docs/sidecar.md §3.2).
//!
//! [`parse`] takes the argument list and the environment as values, so tests
//! never set process environment variables to exercise it.

use std::collections::HashMap;
use std::ffi::{OsStr, OsString};
use std::fmt;
use std::path::PathBuf;

use clap::{Parser, Subcommand};

/// The variable that stands in for `--socket`.
pub const SOCKET_VAR: &str = "ATOMICD_SOCKET";
/// The variable that stands in for `--repository`.
pub const REPOSITORY_VAR: &str = "ATOMICD_REPOSITORY";
/// The variable that stands in for `--identity`.
pub const IDENTITY_VAR: &str = "ATOMICD_IDENTITY";
/// Atomic's configuration directory. libatomic reads it itself; atomicd only
/// refuses to start without it, so it never falls back to `$HOME/.atomic`.
pub const CONFIG_DIR_VAR: &str = "ATOMIC_CONFIG_DIR";

/// What the command line asked for.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Command {
    /// `atomicd serve`.
    Serve(ServeSettings),
    /// `atomicd healthcheck`.
    Healthcheck(HealthcheckSettings),
}

/// The settings of `atomicd serve`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ServeSettings {
    /// Where the socket is bound.
    pub socket: PathBuf,
    /// The root of the working copy served. Checked when the sidecar binds,
    /// not here, because checking it reads the filesystem.
    pub repository: PathBuf,
    /// The name of the identity every record is signed with, or `None` for
    /// the store's default identity (docs/sidecar.md SD4). Loaded when the
    /// sidecar binds, not here, because loading it reads the store.
    pub identity: Option<String>,
}

/// The settings of `atomicd healthcheck`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HealthcheckSettings {
    /// The socket the sidecar serves on.
    pub socket: PathBuf,
}

/// Why the command line was refused.
#[derive(Debug)]
pub enum ConfigError {
    /// clap refused the arguments, or was asked for help or the version.
    /// [`clap::Error::print`] prints it and [`clap::Error::exit_code`] says
    /// how to exit.
    Usage(clap::Error),
    /// A required setting came from neither its flag nor its variable.
    Missing {
        /// The flag, such as `--socket`.
        flag: &'static str,
        /// The variable that stands in for it.
        var: &'static str,
    },
    /// `ATOMIC_CONFIG_DIR` is unset or empty.
    ConfigDirUnset,
    /// `--repository` is not an absolute path.
    RepositoryRelative,
}

impl fmt::Display for ConfigError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            ConfigError::Usage(error) => write!(f, "{error}"),
            ConfigError::Missing { flag, var } => {
                write!(f, "{flag} is required: pass {flag} or set {var}")
            }
            ConfigError::ConfigDirUnset => write!(
                f,
                "{CONFIG_DIR_VAR} must be set to Atomic's configuration directory; \
                 atomicd never falls back to $HOME/.atomic"
            ),
            ConfigError::RepositoryRelative => write!(
                f,
                "--repository ({REPOSITORY_VAR}) must be an absolute path"
            ),
        }
    }
}

impl std::error::Error for ConfigError {}

#[derive(Debug, Parser)]
#[command(
    name = "atomicd",
    about = "Serves libatomic's handlers on a Unix socket for one Atomic repository"
)]
struct Cli {
    #[command(subcommand)]
    command: CliCommand,
}

#[derive(Debug, Subcommand)]
enum CliCommand {
    /// Serve one repository on a Unix socket until SIGTERM or SIGINT.
    Serve {
        /// The socket to bind. Stands in for ATOMICD_SOCKET.
        #[arg(long, value_name = "PATH")]
        socket: Option<PathBuf>,
        /// The absolute path of the working copy's root. Stands in for
        /// ATOMICD_REPOSITORY.
        #[arg(long, value_name = "DIR")]
        repository: Option<PathBuf>,
        /// The name of the identity that signs every record, from the store
        /// under ATOMIC_CONFIG_DIR. Stands in for ATOMICD_IDENTITY. Without
        /// either, the store's default identity signs.
        #[arg(long, value_name = "NAME")]
        identity: Option<String>,
    },
    /// Exit 0 only if the sidecar on the socket reports SERVING within 2 s.
    Healthcheck {
        /// The socket the sidecar serves on. Stands in for ATOMICD_SOCKET.
        #[arg(long, value_name = "PATH")]
        socket: Option<PathBuf>,
    },
}

/// Parses the command line. `args` starts with the program name, as
/// [`std::env::args_os`] does, and `env` holds the process environment. A flag
/// wins over its variable, and an empty variable counts as unset.
pub fn parse<I, T>(args: I, env: &HashMap<OsString, OsString>) -> Result<Command, ConfigError>
where
    I: IntoIterator<Item = T>,
    T: Into<OsString> + Clone,
{
    let cli = Cli::try_parse_from(args).map_err(ConfigError::Usage)?;
    match cli.command {
        CliCommand::Serve {
            socket,
            repository,
            identity,
        } => {
            let socket = setting(socket, env, "--socket", SOCKET_VAR)?;
            let repository = setting(repository, env, "--repository", REPOSITORY_VAR)?;
            let identity = identity.filter(|name| !name.is_empty()).or_else(|| {
                lookup(env, IDENTITY_VAR).map(|name| name.to_string_lossy().into_owned())
            });
            if lookup(env, CONFIG_DIR_VAR).is_none() {
                return Err(ConfigError::ConfigDirUnset);
            }
            if !repository.is_absolute() {
                return Err(ConfigError::RepositoryRelative);
            }
            Ok(Command::Serve(ServeSettings {
                socket,
                repository,
                identity,
            }))
        }
        CliCommand::Healthcheck { socket } => {
            let socket = setting(socket, env, "--socket", SOCKET_VAR)?;
            Ok(Command::Healthcheck(HealthcheckSettings { socket }))
        }
    }
}

fn setting(
    flag_value: Option<PathBuf>,
    env: &HashMap<OsString, OsString>,
    flag: &'static str,
    var: &'static str,
) -> Result<PathBuf, ConfigError> {
    flag_value
        .filter(|value| !value.as_os_str().is_empty())
        .or_else(|| lookup(env, var).map(PathBuf::from))
        .ok_or(ConfigError::Missing { flag, var })
}

fn lookup<'a>(env: &'a HashMap<OsString, OsString>, var: &str) -> Option<&'a OsStr> {
    env.get(OsStr::new(var))
        .map(OsString::as_os_str)
        .filter(|value| !value.is_empty())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn env(pairs: &[(&str, &str)]) -> HashMap<OsString, OsString> {
        pairs
            .iter()
            .map(|(k, v)| (OsString::from(k), OsString::from(v)))
            .collect()
    }

    fn serve(args: &[&str], vars: &[(&str, &str)]) -> Result<Command, ConfigError> {
        let mut argv = vec!["atomicd", "serve"];
        argv.extend_from_slice(args);
        parse(argv, &env(vars))
    }

    #[test]
    fn serve_takes_its_flags() {
        let command = serve(
            &["--socket", "/run/a.sock", "--repository", "/work/repo"],
            &[(CONFIG_DIR_VAR, "/config")],
        )
        .unwrap();
        assert_eq!(
            command,
            Command::Serve(ServeSettings {
                socket: "/run/a.sock".into(),
                repository: "/work/repo".into(),
                identity: None,
            })
        );
    }

    #[test]
    fn variables_stand_in_for_flags() {
        let command = serve(
            &[],
            &[
                (CONFIG_DIR_VAR, "/config"),
                (SOCKET_VAR, "/run/b.sock"),
                (REPOSITORY_VAR, "/work/other"),
            ],
        )
        .unwrap();
        assert_eq!(
            command,
            Command::Serve(ServeSettings {
                socket: "/run/b.sock".into(),
                repository: "/work/other".into(),
                identity: None,
            })
        );
    }

    #[test]
    fn a_flag_wins_over_its_variable() {
        let command = serve(
            &["--socket", "/run/flag.sock", "--repository", "/work/flag"],
            &[
                (CONFIG_DIR_VAR, "/config"),
                (SOCKET_VAR, "/run/var.sock"),
                (REPOSITORY_VAR, "/work/var"),
            ],
        )
        .unwrap();
        assert_eq!(
            command,
            Command::Serve(ServeSettings {
                socket: "/run/flag.sock".into(),
                repository: "/work/flag".into(),
                identity: None,
            })
        );
    }

    fn identity_of(command: Command) -> Option<String> {
        match command {
            Command::Serve(settings) => settings.identity,
            Command::Healthcheck(_) => panic!("not serve"),
        }
    }

    #[test]
    fn identity_comes_from_the_flag_or_the_variable() {
        let args = ["--socket", "/run/a.sock", "--repository", "/work/repo"];

        let mut with_flag = args.to_vec();
        with_flag.extend_from_slice(&["--identity", "alice"]);
        let command = serve(&with_flag, &[(CONFIG_DIR_VAR, "/c")]).unwrap();
        assert_eq!(identity_of(command), Some("alice".to_owned()));

        let command = serve(&args, &[(CONFIG_DIR_VAR, "/c"), (IDENTITY_VAR, "bob")]).unwrap();
        assert_eq!(identity_of(command), Some("bob".to_owned()));

        let command = serve(&with_flag, &[(CONFIG_DIR_VAR, "/c"), (IDENTITY_VAR, "bob")]).unwrap();
        assert_eq!(identity_of(command), Some("alice".to_owned()));
    }

    #[test]
    fn without_an_identity_the_default_is_used() {
        let args = ["--socket", "/run/a.sock", "--repository", "/work/repo"];
        let command = serve(&args, &[(CONFIG_DIR_VAR, "/c")]).unwrap();
        assert_eq!(identity_of(command), None);

        // An empty variable counts as unset, as for every other setting.
        let command = serve(&args, &[(CONFIG_DIR_VAR, "/c"), (IDENTITY_VAR, "")]).unwrap();
        assert_eq!(identity_of(command), None);
    }

    #[test]
    fn a_missing_setting_names_its_flag_and_variable() {
        let error = serve(&["--repository", "/work/repo"], &[(CONFIG_DIR_VAR, "/c")]).unwrap_err();
        let message = error.to_string();
        assert!(message.contains("--socket"), "{message}");
        assert!(message.contains(SOCKET_VAR), "{message}");

        let error = serve(&["--socket", "/run/a.sock"], &[(CONFIG_DIR_VAR, "/c")]).unwrap_err();
        let message = error.to_string();
        assert!(message.contains("--repository"), "{message}");
        assert!(message.contains(REPOSITORY_VAR), "{message}");
    }

    #[test]
    fn an_empty_variable_counts_as_unset() {
        let error = serve(
            &["--repository", "/work/repo"],
            &[(CONFIG_DIR_VAR, "/c"), (SOCKET_VAR, "")],
        )
        .unwrap_err();
        assert!(matches!(
            error,
            ConfigError::Missing {
                flag: "--socket",
                ..
            }
        ));
    }

    #[test]
    fn serve_refuses_an_unset_or_empty_config_dir() {
        let args = ["--socket", "/run/a.sock", "--repository", "/work/repo"];
        for vars in [vec![], vec![(CONFIG_DIR_VAR, "")]] {
            let error = serve(&args, &vars).unwrap_err();
            assert!(matches!(error, ConfigError::ConfigDirUnset));
            assert!(error.to_string().contains(CONFIG_DIR_VAR));
        }
    }

    #[test]
    fn serve_refuses_a_relative_repository() {
        let error = serve(
            &["--socket", "/run/a.sock", "--repository", "work/repo"],
            &[(CONFIG_DIR_VAR, "/c")],
        )
        .unwrap_err();
        assert!(matches!(error, ConfigError::RepositoryRelative));
        assert!(error.to_string().contains("--repository"));
    }

    #[test]
    fn healthcheck_takes_its_socket_from_the_flag_or_the_variable() {
        let command = parse(
            ["atomicd", "healthcheck", "--socket", "/run/flag.sock"],
            &env(&[(SOCKET_VAR, "/run/var.sock")]),
        )
        .unwrap();
        assert_eq!(
            command,
            Command::Healthcheck(HealthcheckSettings {
                socket: "/run/flag.sock".into()
            })
        );

        let command = parse(
            ["atomicd", "healthcheck"],
            &env(&[(SOCKET_VAR, "/run/var.sock")]),
        )
        .unwrap();
        assert_eq!(
            command,
            Command::Healthcheck(HealthcheckSettings {
                socket: "/run/var.sock".into()
            })
        );
    }

    #[test]
    fn healthcheck_does_not_need_the_config_dir() {
        assert!(parse(["atomicd", "healthcheck", "--socket", "/s"], &env(&[])).is_ok());
    }

    #[test]
    fn an_unknown_subcommand_is_a_usage_error() {
        let error = parse(["atomicd", "frobnicate"], &env(&[])).unwrap_err();
        assert!(matches!(error, ConfigError::Usage(_)));
    }
}
