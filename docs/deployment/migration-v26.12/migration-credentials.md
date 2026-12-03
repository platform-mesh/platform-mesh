# Migrate to credential Secret references

This is an in-place upgrade for existing installations. Fresh installs need no migration. Keep the working passwords; generating new bootstrap admin credentials does not change an account already stored in Keycloak.

1. **Back up PostgreSQL, credential Secrets, and installation values securely.** Keep the current configuration applied. Each referenced Secret must already contain the working `username` and `password`. For the shared database, make sure `cnpg-keycloak-user` matches the working Keycloak database credentials, previously held in `keycloak-db-credentials`. Stop if credentials are missing or inconsistent.

2. **Protect Secrets before removing any values or upgrading.** Adjust the namespace and names below; include custom credential Secrets and retain the legacy `keycloak-db-credentials` Secret if present:

   ```sh
   kubectl -n platform-mesh-system annotate secret \
     cnpg-keycloak-user cnpg-openfga-user keycloak-admin \
     helm.sh/resource-policy=keep --overwrite
   ```

   For Argo CD, also set `Prune=false` in each Secret's `argocd.argoproj.io/sync-options` annotation, preserving other options. Verify these annotations are present before continuing. Do not uninstall/reinstall: Helm uninstall can use retention settings from its stored release manifest instead of the live Secret.

3. **Add the new references alongside the existing settings.** Keep old values until the infra upgrade completes; the old chart still needs them, including custom `existingSecret` references. Under the infra service's `values`, use this mapping:

   | Old value (remove after upgrade) | Replacement |
   | --- | --- |
   | `cnpg.roles.keycloak.password` / `existingSecret` | `cnpg.roles.keycloak.secretRef` |
   | `cnpg.roles.openfga.password` / `existingSecret` | `cnpg.roles.openfga.secretRef` |
   | `keycloak.operator.db.password` / `existingSecret` | `keycloak.operator.db.secretRef` |
   | `keycloak.operator.admin.password` / `existingSecret` | `keycloak.operator.admin.secretRef` |
   | `credentials.enabled` | Remove; PMO generates missing referenced Secrets |

   For the shared database, align Keycloak's DB reference with its CNPG role reference and OpenFGA's `datastore.existingSecret` with its role reference. Preserve the admin Secret and username in `pm-keycloak-operator.keycloakSecret` and `initContainer.keycloakUser` (service values). Native-generated admins use `keycloak-initial-admin` and `temp-admin`; explicitly reference them instead of the new `keycloak-admin` default.

   Put custom settings under `PlatformMesh.spec.values.services`; `pmctl quickstart` replaces the shipped profile. External database credentials remain user-supplied.

4. **Apply the additional references, upgrade PMO, then infra.** Remove the old settings only after the infra upgrade completes. PMO preserves existing Secret data and maintains the retention annotations. The default shared database now uses `cnpg-keycloak-user` directly; the separate `keycloak-db-credentials` is no longer needed by Keycloak.

5. **Verify before removing backups or unused Secrets.** Confirm credential data is unchanged and, where enabled, CNPG is Ready, Keycloak and OpenFGA connect to PostgreSQL, and the existing admin login still works. If verification fails, stop the rollout and restore the previous chart/configuration with the backed-up credentials; do not delete Secrets to trigger generation.
