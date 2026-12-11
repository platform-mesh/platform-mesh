> [!WARNING]
> This Repository is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# platform-mesh - pm-authentication-operator

## Description

pm-authentication-operator makes kcp authenticate the users of an organization
in the organization's workspaces. It does not talk to any identity provider:
it turns the OIDC information an identity provider's operator publishes into
kcp authentication configuration.

The `WorkspaceAuthenticationConfiguration` of `root:orgs`, where users list
and create organizations before they are in one, is not the operator's: the
platform-mesh-operator renders it from the installation's settings.

## Provider contract

Whatever provisions identity for an organization publishes the result in the
`AccountInfo` named `account` of the organization workspace:

| Field | Meaning |
| --- | --- |
| `spec.oidc.issuerUrl` | Issuer of the tokens the organization's users present. |
| `spec.oidc.clients[*].clientId` | Clients of the organization; their IDs are the trusted audiences. |
| `spec.oidc.ca` | Optional CA bundle (PEM) the issuer's certificate is verified against. |

Today that is the pm-keycloak-operator (one Keycloak realm per organization)
or, with an external issuer shared by all organizations, the account-operator.

Until the issuer and at least one client are published, initialization of the
organization workspace waits. Later changes are picked up by the controller
role.

## What it creates

For an organization `<org>`, in `root:orgs`:

- a `WorkspaceAuthenticationConfiguration` named `<org>` that trusts the
  published issuer for the published client IDs (and `--additional-audiences`),
  mapping `--user-claim` to the username and `--group-claim` to the groups;
- a reference to it in every `WorkspaceType` labelled
  `core.platform-mesh.io/org=<org>`.

## Organizations that share an issuer

With one issuer for all organizations the issuer alone does not tell
organizations apart. `--require-org-group` adds a rule to every organization's
configuration: a token is only accepted if its groups (`--group-claim`)
contain `--org-group-prefix` followed by the organization's name. The claim
may be a list or a single group; a token without it is rejected.

The platform-mesh-operator sets both from `spec.authentication.oidc` of the
PlatformMesh resource, and makes the account-operator refuse the creation of
an organization by someone who is not in its group.

A token without the group gets `401 Unauthorized` in the organization: kcp
does not authenticate it. That includes tokens issued without the scope that
adds the groups claim.

## Limits

- kcp accepts a configuration it cannot use and only logs
  `Failed to start workspace authenticator` in the front proxy; every token
  is then answered with `401` in that organization. The rule this operator
  generates is tested against kcp's own compiler, but an issuer kcp cannot
  reach or verify shows up the same way.
- kcp caches the authenticators it built from a configuration. A changed
  issuer can take up to two hours until every shard uses it.
- An organization that existed before this operator was installed has no
  `root:authentication` terminator: its configuration stays in `root:orgs`
  when the organization is deleted.
- The configuration of `root:orgs` carries no group rule: every user of a
  shared issuer can list all organizations. What they can do there is a
  matter of authorization.

## Roles

One command, `server`, runs the roles named by `--roles` (all by default),
each on a manager of its own:

| Role | Purpose |
| --- | --- |
| `controller` | Reconciles the `AccountInfo` of every organization and keeps the organization's configuration in step with it. Covers organizations that existed before the operator and issuers that change. |
| `initializer` | Initializer `root:authentication` for organization workspaces: a new organization only becomes ready once its configuration exists. |
| `terminator` | Terminator `root:authentication`: removes the configuration. |

## Getting started

- For running and building the operator, please refer to the [CONTRIBUTING.md](../../CONTRIBUTING.md) file in this repository.

## Requirements

pm-authentication-operator requires an installation of go. Checkout the [go.mod](go.mod) for the required go version and dependencies.

## Contributing

Please refer to the [CONTRIBUTING.md](../../CONTRIBUTING.md) file in this repository for instructions on how to contribute to platform-mesh.

## Code of Conduct

Please refer to our [Code of Conduct](https://github.com/platform-mesh/.github/blob/main/CODE_OF_CONDUCT.md) for information on the expected conduct for contributing to Platform Mesh.

<p align="center"><img alt="Bundesministerium für Wirtschaft und Energie (BMWE)-EU funding logo" src="https://apeirora.eu/assets/img/BMWK-EU.png" width="400"/></p>
