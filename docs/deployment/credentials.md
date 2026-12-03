# Installation credentials

The infra chart references Secrets; PMO generates missing credentials for enabled CNPG/Keycloak components in every profile, using random 256-bit passwords. Existing Secret data is preserved. PMO adds Helm `keep` and Argo `Prune=false` annotations. Generated Secrets survive uninstall; back up credentials with PostgreSQL.

| Infra value | Default Secret | Default username |
| --- | --- | --- |
| `cnpg.roles.keycloak.secretRef` | `cnpg-keycloak-user` | `keycloak` |
| `cnpg.roles.openfga.secretRef` | `cnpg-openfga-user` | `openfga` |
| `keycloak.operator.admin.secretRef` | `keycloak-admin` | `keycloak-admin` |

## Supplied Secrets

Create Secrets with `username` and `password` keys in the infra target namespace, normally `platform-mesh-system`, before installation. CNPG usernames must match `cnpg.roles.<role>.username`. A missing role or admin Secret is generated, including custom names. Installing the infra chart without PMO requires supplying these Secrets yourself.

Keep consumers aligned when changing names:

- `keycloak.operator.db.secretRef` defaults to `cnpg-keycloak-user`; set it to the Keycloak role Secret, or a supplied Secret for an external database. PMO does not generate external database credentials.
- Set the OpenFGA service's `datastore.existingSecret` to its role Secret.
- Set the `pm-keycloak-operator` service's `keycloakSecret` and `initContainer.keycloakUser` to the admin Secret and username.

## Upgrades

Inline passwords, infra `existingSecret`, and `credentials.enabled` are no longer supported. Follow the [credential migration](migration-v26.12/migration-credentials.md) **before changing values or upgrading**.

## Password changes and access

Edit a database Secret to change its password. CNPG updates the role; the Keycloak operator detects referenced Secret changes. Restart OpenFGA to reload its credential environment variables. PMO does not rotate existing credentials.

Change admin passwords in Keycloak, then update the admin Secret. Retrieve credentials from the Secret named by `Keycloak.spec.bootstrapAdmin.user.secret`, or source `contrib/tilt/env.sh` for local testing.
