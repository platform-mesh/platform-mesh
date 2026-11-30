# Installation credentials

Keycloak generates admin credentials natively. Database password generation is enabled for kind and opt-in elsewhere.

| Secret | Default username | Created by |
| --- | --- | --- |
| keycloak-initial-admin | temp-admin | Keycloak operator |
| cnpg-keycloak-user | keycloak | User or platform-mesh-operator |
| cnpg-openfga-user | openfga | User or platform-mesh-operator |

## Configuration

Supply both database Secrets in the runtime namespace (normally `platform-mesh-system`), with `username` and `password` keys. Usernames must match `cnpg.roles.<role>.username`. For custom Secret names, set `cnpg.roles.<role>.existingSecret`; also set the OpenFGA service's `datastore.existingSecret` to match its role Secret. Supplied references are never generated or overwritten.

Alternatively, set `spec.values.services.infra.values.credentials.enabled: true` on the PlatformMesh resource, or `components.services.infra.values.credentials.enabled: true` in a custom profile. PMO creates missing CNPG credentials before deploying components. Setting it to `false` preserves existing Secrets and native admin generation.

Generated passwords have 256 bits of randomness. Existing and compatible legacy passwords are preserved. Secrets survive uninstall: back them up with PostgreSQL. Deleting Secrets does not rotate database passwords.

Under the infra service values:

- `keycloak.operator.admin.existingSecret` selects supplied admin credentials. Also set the `pm-keycloak-operator` service's `keycloakSecret` and `initContainer.keycloakUser` to match.
- `keycloak.operator.db.existingSecret` selects supplied database credentials; required for external databases unless `db.password` is set.
- Existing Secrets need `username`/`password` keys and cannot be combined with the corresponding password override.
- For explicit shared-database passwords, prefer `cnpg.roles.<role>.password`. If also setting `keycloak.operator.db.password`, keep it equal to the Keycloak role password.

## Existing installations

`pmctl quickstart` preserves credential settings when replacing the profile. Ordinary Helm upgrades retain profiles, so older kind profiles need an explicit generation opt-in.

To migrate legacy credentials:

1. Keep existing password overrides during the first chart upgrade, which adds Secret retention annotations.
2. Enable `credentials.enabled`. Remove obsolete `credentials-image` profile entries if upgrading from the Job implementation.
3. After that upgrade, set `keycloak.operator.admin.existingSecret` to the existing admin Secret before removing its password override. Keep the `pm-keycloak-operator` Secret and username settings aligned.
4. Remove database password overrides only after the retention upgrade. Keycloak can read `cnpg-keycloak-user` directly, or retain `keycloak.operator.db.existingSecret: keycloak-db-credentials`. PMO rejects conflicting credentials.

Do not switch an existing database to `keycloak-initial-admin`: changing the bootstrap Secret does not reset its stored admin account.

## Retrieve admin credentials

Use the Secret referenced by `Keycloak.spec.bootstrapAdmin.user.secret` (`keycloak-initial-admin` for fresh installs), or source `contrib/tilt/env.sh` to load `KEYCLOAK_ADMIN_USER` and `KEYCLOAK_ADMIN_PASSWORD`.
