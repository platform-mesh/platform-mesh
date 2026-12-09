> [!WARNING]
> This Repository is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# platform-mesh - pm-authentication-operator

## Description

pm-authentication-operator makes kcp authenticate the users of an organization
in the organization's workspaces. It does not talk to any identity provider:
it turns the OIDC information an identity provider's operator publishes into
kcp authentication configuration.

It is not deployed yet. The pm-keycloak-operator still creates the
authentication configuration of an organization itself; a follow-up change
moves that responsibility here.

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
organization workspace waits.

## What it creates

For an organization `<org>`, in `root:orgs`:

- a `WorkspaceAuthenticationConfiguration` named `<org>` that trusts the
  published issuer for the published client IDs (and `--additional-audiences`),
  mapping `--user-claim` to the username and `--group-claim` to the groups;
- a reference to it in every `WorkspaceType` labelled
  `core.platform-mesh.io/org=<org>`.

## Commands

| Command | Purpose |
| --- | --- |
| `initializer` | Initializer `root:authentication` for organization workspaces: creates the organization's WorkspaceAuthenticationConfiguration. |
| `terminator` | Terminator `root:authentication`: removes it. |

## Getting started

- For running and building the operator, please refer to the [CONTRIBUTING.md](../../CONTRIBUTING.md) file in this repository.

## Requirements

pm-authentication-operator requires an installation of go. Checkout the [go.mod](go.mod) for the required go version and dependencies.

## Contributing

Please refer to the [CONTRIBUTING.md](../../CONTRIBUTING.md) file in this repository for instructions on how to contribute to platform-mesh.

## Code of Conduct

Please refer to our [Code of Conduct](https://github.com/platform-mesh/.github/blob/main/CODE_OF_CONDUCT.md) for information on the expected conduct for contributing to Platform Mesh.

<p align="center"><img alt="Bundesministerium für Wirtschaft und Energie (BMWE)-EU funding logo" src="https://apeirora.eu/assets/img/BMWK-EU.png" width="400"/></p>
