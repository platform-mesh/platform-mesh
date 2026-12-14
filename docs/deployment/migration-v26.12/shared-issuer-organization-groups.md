# Shared OIDC issuer: organizations need their group

This affects installations that run without Keycloak on an external issuer
(`feature-disable-keycloak` with `spec.authentication.oidc`, for example Dex).
Installations with Keycloak need no migration.

## What changes

Before, kcp trusted the issuer globally: every user of the issuer was
authenticated in every workspace, and organizations were kept apart by
authorization only. Now kcp trusts the issuer per workspace, and in the
workspaces of an organization only for tokens that carry the organization's
group:

- the group of the organization `acme` is `spec.authentication.oidc.organizationGroupPrefix`
  followed by `acme`; with an empty prefix it is `acme`;
- a token without that group gets `401 Unauthorized` in the workspaces of
  `acme`, whatever roles the user has there;
- creating an organization needs membership in its group (kcp administrators
  are exempt);
- `root:orgs`, where the portal lists and creates organizations, needs no group.

`kcp.auth.oidc` of the infra chart is no longer set by the platform-mesh-operator.

## Before upgrading

1. Decide on `organizationGroupPrefix`. A prefix keeps organization groups
   apart from the other groups of the issuer, for example `platform-mesh:`.
2. For every existing organization, create the group in the identity provider
   and add the users of the organization to it. List the organizations with
   `kubectl get accounts.core.platform-mesh.io` in `root:orgs`.
3. Make sure tokens carry the groups: the clients of the portal and of
   kubeconfigs must request the scope that puts groups into the token
   (`groups` for Dex; `spec.authentication.oidc.kubectlScopes` for kubeconfigs)
   and the claim must be the one named by `groupsClaim`.
4. Set `organizationGroupPrefix` in the PlatformMesh resource together with the upgrade.

## After upgrading

- The pm-authentication-operator creates the WorkspaceAuthenticationConfiguration
  of every existing organization from its AccountInfo; nothing has to be
  recreated. Check with `kubectl get workspaceauthenticationconfigurations` in `root:orgs`.
- Remove `kcp.auth.oidc` from your own values if you set it there
  (`spec.values`, `spec.infraValues`, a custom profile). While it is set, the
  issuer stays trusted in every workspace and the group rule has no effect.
- kcp shards cache the authentication of a workspace for up to two hours.
  Requests that go through a token review (the GraphQL gateway) may follow the
  previous setup for that long; restart the shards to switch at once.
- Users log in again to get a token with the groups.
