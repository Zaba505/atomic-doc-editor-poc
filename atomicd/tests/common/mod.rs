//! Fixtures shared by the integration tests (docs/sidecar.md §3.8).

use std::path::Path;

use atomic_identity::{Identity, IdentityStore, KeyPair};

/// The name of the identity [`add_identity`] makes the store's default in
/// every fixture.
pub const SIDECAR_IDENTITY: &str = "sidecar";

/// Adds an identity named `name`, with its secret key, to the identity store
/// under the configuration directory `config_dir`, creating the store if it
/// is missing. With `default`, it becomes the store's default identity.
pub fn add_identity(config_dir: &Path, name: &str, default: bool) -> Identity {
    let mut store = IdentityStore::open(&config_dir.join("identities")).unwrap();
    let keypair = KeyPair::generate();
    let identity = Identity::new(name, &keypair);
    store.save_with_keypair(&identity, &keypair, None).unwrap();
    if default {
        store.set_default(&identity.id).unwrap();
    }
    identity
}
