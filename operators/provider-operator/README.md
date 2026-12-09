> [!WARNING]
> This Repository is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# platform-mesh - provider-operator

## Description

provider-operator onboards providers into Platform Mesh. It is being split out of
[platform-mesh-operator](../platform-mesh-operator). It has a Helm chart
([charts/provider-operator](../../charts/provider-operator)), but no profile installs it yet.

## API description

- **Provider** - a provider in kcp. The reconciler creates its workspace under
  `root:providers` and a kubeconfig scoped to that workspace. Not moved yet:
  platform-mesh-operator still reconciles it.

## Status

- The operator has no controllers yet; the Provider controller moves here next.
- `ManagedProvider` is not reconciled here, and the API is going away.
  platform-mesh-operator keeps reconciling ManagedProviders.

## Getting started

- For running and building the operator, please refer to the [CONTRIBUTING.md](CONTRIBUTING.md) file.
- `go run . operator --help` lists the flags. Names and defaults are the same as in platform-mesh-operator.

## Requirements

provider-operator requires an installation of go. Checkout the [go.mod](go.mod) for the required go version and dependencies.

## Contributing

Please refer to the [CONTRIBUTING.md](../../CONTRIBUTING.md) file in this repository for instructions on how to contribute to platform-mesh.

## Code of Conduct

Please refer to our [Code of Conduct](https://github.com/platform-mesh/.github/blob/main/CODE_OF_CONDUCT.md) for information on the expected conduct for contributing to Platform Mesh.

<p align="center"><img alt="Bundesministerium für Wirtschaft und Energie (BMWE)-EU funding logo" src="https://apeirora.eu/assets/img/BMWK-EU.png" width="400"/></p>
