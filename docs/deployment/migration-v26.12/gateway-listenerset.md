# Migrate to the ListenerSet

Platform Mesh no longer creates a `Gateway`. The infra chart adds its listeners to an existing Gateway with a `ListenerSet` named `platform-mesh`, and the routes of all charts attach to that `ListenerSet`. Two setups are supported:

- **Bundled Traefik:** platform-mesh-prerequisites creates the Gateway `traefik-gateway`. This is the default.
- **Your own Gateway:** any Gateway whose controller supports `ListenerSet`, named with `gateway.name` and `gateway.namespace` of the platform-mesh-operator chart.

The Gateway `k8sapi-gateway` and the option to choose only a `GatewayClass` are gone.

## Before upgrading

1. Install the Gateway API CRDs v1.7.1. platform-mesh-prerequisites no longer installs them, and the bundled Traefik 3.8 needs v1.7.0 or later. The CRDs that earlier releases installed with Helm stay on the cluster; `--force-conflicts` takes them over.

   ```shell
   kubectl apply --server-side --force-conflicts \
     --filename https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.7.1/standard-install.yaml
   ```

2. Remove the values that no longer exist. The charts fail to render while they are set.

   | Removed value | Replacement |
   | --- | --- |
   | `gateway.className` of platform-mesh-operator | none with the bundled Traefik; `gateway.name` and `gateway.namespace` for your own Gateway |
   | `gatewayApi.name` of the infra and extension-manager-operator service values | none; the routes attach to the `ListenerSet` |
   | `gatewayApi.infrastructure` of the infra service values | `spec.infrastructure` of the Gateway; `traefik.gateway.infrastructure` of platform-mesh-prerequisites for the bundled Traefik |
   | `gateway.name` and `gateway.namespace` of the terminal-controller-manager service values | none; the terminal routes attach to the `ListenerSet` |
   | `traefik-crds.gatewayAPI` and `traefik-crds.gatewayAPIExperimental` of platform-mesh-prerequisites | the `kubectl apply` of step 1 |
   | `traefik.service.type` of platform-mesh-prerequisites | `traefik.service.spec.type`; Traefik chart 43 rejects the old key |

   Explicit `gatewayApi.httpRoute.parentRefs` of a service keep working and take precedence. Point them at the `ListenerSet` (`kind: ListenerSet`, `name: platform-mesh`) or drop them.

## Upgrading

Upgrade platform-mesh-prerequisites first, with Traefik enabled as before. It upgrades Traefik to 3.8 and creates the Gateway `traefik-gateway`, which allows ListenerSets from its own namespace. Then upgrade platform-mesh-operator. The infra chart removes `k8sapi-gateway` and creates the `ListenerSet`; the address of the Traefik Service does not change.

Routes are not served between the removal of `k8sapi-gateway` and the moment all routes are attached to the `ListenerSet`.

## Using another Gateway API controller

A Gateway that Platform Mesh created with `gateway.className` has to be replaced by one you create. It needs a listener of its own, as every Gateway does, and has to allow ListenerSets from the namespace of Platform Mesh in `spec.allowedListeners`. Its controller has to support `ListenerSet`. The [installation guide](https://platform-mesh.github.io/main/how-to-guides/install-platform-mesh#bring-your-own-gateway) has an example.

Set on the platform-mesh-operator chart:

```yaml
gateway:
  name: <name of your Gateway>
  namespace: <namespace of your Gateway>   # empty: the release namespace
```
