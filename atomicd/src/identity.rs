//! The one identity the sidecar signs every record with (docs/sidecar.md SD4,
//! §3.5).
//!
//! The sidecar loads it once, at startup, from the identity store under
//! `ATOMIC_CONFIG_DIR`. It opens the store with
//! [`IdentityStore::open_default_existing`], which never writes: libatomic's
//! own `open_default` creates the store's files when they are missing, even on
//! a read (docs/sidecar.md W10), and the store is mounted read-only.
//!
//! Callers never name, choose or see the identity. Its secret key stays in
//! this process, and neither it nor the identity's DID is ever logged; the
//! [`fmt::Debug`] form shows only the identity's name.

use std::fmt;
use std::io;

use atomic_canonical::did::did_for_public_key;
use atomic_core::change::Author;
use atomic_identity::{Identity, IdentityError, IdentityStore};
use atomic_repository::record::SigningIdentity;

use crate::config::{CONFIG_DIR_VAR, IDENTITY_VAR};

/// The identity the sidecar records and signs as, with its secret key.
pub struct SidecarIdentity {
    /// The identity as the store holds it, public parts only: what
    /// `atomic_remote::auth::token::get_token` mints a token for.
    identity: Identity,
    name: String,
    email: Option<String>,
    /// The public key in base32, as a change's author carries it.
    public_key: String,
    signer_did: String,
    secret_key: [u8; 32],
}

impl fmt::Debug for SidecarIdentity {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("SidecarIdentity")
            .field("name", &self.name)
            .finish_non_exhaustive()
    }
}

impl SidecarIdentity {
    /// Loads `name`, or the store's default identity when `name` is `None`,
    /// with its key pair, from the store under `ATOMIC_CONFIG_DIR`. Never
    /// writes to the store.
    pub fn load(name: Option<&str>) -> Result<Self, IdentityLoadError> {
        let store = IdentityStore::open_default_existing()
            .map_err(|error| IdentityLoadError::Store(Wanted::from(name), error))?;
        Self::from_store(&store, name)
    }

    /// Loads `name`, or `store`'s default identity when `name` is `None`, with
    /// its key pair.
    pub fn from_store(
        store: &IdentityStore,
        name: Option<&str>,
    ) -> Result<Self, IdentityLoadError> {
        let identity = match name {
            Some(name) => store.load_by_name(name).map_err(|error| match error {
                IdentityError::NotFound { .. } => IdentityLoadError::NotFound(name.to_owned()),
                error => IdentityLoadError::Unreadable(Wanted::from(Some(name)), error),
            })?,
            None => store
                .get_default()
                .map_err(|error| IdentityLoadError::Unreadable(Wanted::Default, error))?
                .ok_or(IdentityLoadError::NoDefault)?,
        };
        // The same key the CLI's record path loads to sign (atomic-cli's
        // `Record::resolve_signing_identity`), except that an identity that
        // cannot sign stops the sidecar rather than recording unsigned.
        let keypair = store
            .load_keypair(&identity.id, None)
            .map_err(|error| IdentityLoadError::NoSecretKey(identity.name.clone(), error))?;
        Ok(Self::new(&identity, *keypair.secret.as_bytes()))
    }

    fn new(identity: &Identity, secret_key: [u8; 32]) -> Self {
        Self {
            identity: identity.clone(),
            name: identity.name.clone(),
            email: identity.email.clone(),
            public_key: identity.public_key_base32(),
            signer_did: did_for_public_key(&identity.public_key),
            secret_key,
        }
    }

    /// The identity's name: the only form of it a caller can name, and the
    /// recorded change's author name.
    pub fn name(&self) -> &str {
        &self.name
    }

    /// The identity as the store holds it, without its secret key: what the
    /// setup service mints its bearer tokens for (docs/sidecar.md §12.4).
    pub fn identity(&self) -> &Identity {
        &self.identity
    }

    /// The author a recorded change carries: the identity's name, email and
    /// public key, as libatomic's author resolution builds it.
    pub fn author(&self) -> Author {
        Author::with_identity(
            self.name.clone(),
            self.email.clone(),
            self.public_key.clone(),
        )
    }

    /// The signing credentials `RecordOptions::with_signing_identity` takes,
    /// built as atomic-cli's `Record::resolve_signing_identity` builds them.
    ///
    /// Never log the result, or a `RecordOptions` holding it: upstream derives
    /// `Debug` on both, and that form prints the secret key.
    pub fn signing_identity(&self) -> SigningIdentity {
        SigningIdentity {
            signer_did: self.signer_did.clone(),
            secret_key: self.secret_key,
        }
    }
}

/// The identity a start asked for: a named one, or the store's default.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Wanted {
    /// `--identity <name>` or `ATOMICD_IDENTITY`.
    Named(String),
    /// Neither was given.
    Default,
}

impl From<Option<&str>> for Wanted {
    fn from(name: Option<&str>) -> Self {
        match name {
            Some(name) => Wanted::Named(name.to_owned()),
            None => Wanted::Default,
        }
    }
}

impl fmt::Display for Wanted {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Wanted::Named(name) => write!(f, "identity '{name}'"),
            Wanted::Default => write!(f, "the default identity"),
        }
    }
}

/// Why the sidecar's identity could not be loaded. Every one stops startup.
#[derive(Debug)]
pub enum IdentityLoadError {
    /// The store could not be opened; most often it does not exist.
    Store(Wanted, IdentityError),
    /// No identity in the store has the name asked for.
    NotFound(String),
    /// No name was asked for, and the store has no default identity.
    NoDefault,
    /// The identity has no secret key, or one that cannot be used to sign.
    NoSecretKey(String, IdentityError),
    /// The identity could not be read for another reason.
    Unreadable(Wanted, IdentityError),
}

impl fmt::Display for IdentityLoadError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            IdentityLoadError::Store(wanted, IdentityError::Io(error))
                if error.kind() == io::ErrorKind::NotFound =>
            {
                write!(
                    f,
                    "there is no identity store under {CONFIG_DIR_VAR}, so {wanted} \
                     cannot be loaded; atomicd never creates one"
                )
            }
            IdentityLoadError::Store(wanted, error) => write!(
                f,
                "the identity store under {CONFIG_DIR_VAR} could not be opened, so {wanted} \
                 cannot be loaded: {error}"
            ),
            IdentityLoadError::NotFound(name) => write!(
                f,
                "identity '{name}' (--identity, {IDENTITY_VAR}) is not in the identity store"
            ),
            IdentityLoadError::NoDefault => write!(
                f,
                "there is no default identity in the identity store; pass --identity \
                 ({IDENTITY_VAR}) or set a default identity"
            ),
            IdentityLoadError::NoSecretKey(name, error) => write!(
                f,
                "identity '{name}' has no usable secret key, so it cannot sign records: {error}"
            ),
            IdentityLoadError::Unreadable(wanted, error) => {
                write!(
                    f,
                    "{wanted} could not be read from the identity store: {error}"
                )
            }
        }
    }
}

impl std::error::Error for IdentityLoadError {}

#[cfg(test)]
mod tests {
    use super::*;
    use atomic_identity::KeyPair;
    use tempfile::TempDir;

    /// A store in a fresh directory. `IdentityStore::open` creates it, which
    /// `load` never does.
    fn store() -> (TempDir, IdentityStore) {
        let dir = TempDir::new().unwrap();
        let store = IdentityStore::open(&dir.path().join("identities")).unwrap();
        (dir, store)
    }

    fn add(store: &mut IdentityStore, name: &str, default: bool) -> (Identity, KeyPair) {
        let keypair = KeyPair::generate();
        let identity = Identity::new(name, &keypair);
        store.save_with_keypair(&identity, &keypair, None).unwrap();
        if default {
            store.set_default(&identity.id).unwrap();
        }
        (identity, keypair)
    }

    #[test]
    fn a_named_identity_is_loaded_with_its_key() {
        let (_dir, mut store) = store();
        add(&mut store, "default", true);
        let (identity, keypair) = add(&mut store, "agent", false);

        let loaded = SidecarIdentity::from_store(&store, Some("agent")).unwrap();
        assert_eq!(loaded.name(), "agent");
        assert_eq!(loaded.author().name, "agent");
        assert_eq!(
            loaded.author().identity.as_deref(),
            Some(identity.public_key_base32().as_str())
        );
        let signing = loaded.signing_identity();
        assert_eq!(signing.secret_key, *keypair.secret.as_bytes());
        assert_eq!(signing.signer_did, did_for_public_key(&identity.public_key));
    }

    #[test]
    fn without_a_name_the_default_identity_is_loaded() {
        let (_dir, mut store) = store();
        add(&mut store, "other", false);
        add(&mut store, "default", true);

        let loaded = SidecarIdentity::from_store(&store, None).unwrap();
        assert_eq!(loaded.name(), "default");
    }

    #[test]
    fn a_missing_name_is_not_found_and_named() {
        let (_dir, mut store) = store();
        add(&mut store, "default", true);

        let error = SidecarIdentity::from_store(&store, Some("ghost")).unwrap_err();
        assert!(matches!(error, IdentityLoadError::NotFound(_)));
        assert!(error.to_string().contains("'ghost'"), "{error}");
    }

    #[test]
    fn no_default_says_so() {
        let (_dir, mut store) = store();
        add(&mut store, "agent", false);

        let error = SidecarIdentity::from_store(&store, None).unwrap_err();
        assert!(matches!(error, IdentityLoadError::NoDefault));
        assert!(error.to_string().contains("no default identity"), "{error}");
    }

    #[test]
    fn an_identity_without_a_secret_key_is_refused_and_named() {
        let (_dir, mut store) = store();
        let keypair = KeyPair::generate();
        let identity = Identity::new("public-only", &keypair);
        store.save(&identity).unwrap();
        store.set_default(&identity.id).unwrap();

        let error = SidecarIdentity::from_store(&store, None).unwrap_err();
        assert!(matches!(error, IdentityLoadError::NoSecretKey(..)));
        assert!(error.to_string().contains("'public-only'"), "{error}");
    }

    #[test]
    fn debug_shows_only_the_name() {
        let (_dir, mut store) = store();
        add(&mut store, "agent", true);
        let loaded = SidecarIdentity::from_store(&store, None).unwrap();
        let signing = loaded.signing_identity();

        let debug = format!("{loaded:?}");
        assert!(debug.contains("agent"), "{debug}");
        assert!(!debug.contains(&signing.signer_did), "{debug}");
        assert!(!debug.contains(&loaded.public_key), "{debug}");
        assert!(!debug.contains("secret"), "{debug}");
    }
}
