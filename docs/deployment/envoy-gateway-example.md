# Running Platform Mesh with Envoy Gateway

Platform Mesh creates no `Gateway`. It adds its listeners to an existing Gateway with a
`ListenerSet` and attaches its `HTTPRoute` and `TLSRoute` resources to them, so it runs on any
Gateway API controller that supports `ListenerSet` and TLS passthrough. This example uses
[Envoy Gateway](https://gateway.envoyproxy.io/) on a cluster with LoadBalancer support. It
follows the [installation guide](https://platform-mesh.github.io/main/how-to-guides/install-platform-mesh#bring-your-own-gateway)
and was tested with Envoy Gateway 1.10.1 and Gateway API 1.7.1.

## 1. Install the Gateway API CRDs and Envoy Gateway

Install the Gateway API CRDs of the upstream release, then the CRDs of Envoy Gateway and the
controller. The controller chart is installed with `--skip-crds`, because it would otherwise
try to replace the Gateway API CRDs with the older ones it bundles.

```shell
kubectl apply --server-side \
  --filename https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.7.1/standard-install.yaml

helm template envoy-gateway-crds oci://docker.io/envoyproxy/gateway-crds-helm \
  --version v1.10.1 \
  --set crds.gatewayAPI.enabled=false \
  --set crds.envoyGateway.enabled=true \
  | kubectl apply --server-side --filename -

helm upgrade --install envoy-gateway oci://docker.io/envoyproxy/gateway-helm \
  --version v1.10.1 \
  --namespace envoy-gateway-system \
  --create-namespace \
  --skip-crds \
  --wait
```

## 2. Create the GatewayClass and the Gateway

The Gateway allows ListenerSets from `platform-mesh-system`. Its HTTP listener is only there
because every Gateway needs a listener of its own; Platform Mesh does not use it.

```shell
kubectl create namespace gateway-system

kubectl apply --filename - <<'YAML'
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: envoy
spec:
  controllerName: gateway.envoyproxy.io/gatewayclass-controller
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: platform-mesh
  namespace: gateway-system
spec:
  gatewayClassName: envoy
  allowedListeners:
    namespaces:
      from: Selector
      selector:
        matchLabels:
          kubernetes.io/metadata.name: platform-mesh-system
  listeners:
    - name: http
      port: 80
      protocol: HTTP
YAML

kubectl --namespace gateway-system wait \
  --for=jsonpath='{.status.addresses[0].value}' \
  gateway/platform-mesh --timeout=10m

load_balancer_address=$(kubectl --namespace gateway-system \
  get gateway platform-mesh \
  --output jsonpath='{.status.addresses[0].value}')

echo "LoadBalancer address: ${load_balancer_address}"
```

Point the base domain and its wildcard at this address.

## 3. Install the prerequisites without Traefik

```shell
platform_mesh_version='<version>'

helm upgrade --install platform-mesh-prerequisites \
  oci://ghcr.io/platform-mesh/helm-charts/platform-mesh-prerequisites \
  --version "${platform_mesh_version}" \
  --namespace platform-mesh-system \
  --create-namespace \
  --set traefik-crds.enabled=false \
  --wait \
  --timeout 15m
```

## 4. Install Platform Mesh

```shell
base_domain=platform.example.com

helm upgrade --install platform-mesh-operator \
  oci://ghcr.io/platform-mesh/helm-charts/platform-mesh-operator \
  --version "${platform_mesh_version}" \
  --namespace platform-mesh-system \
  --set ocm.enabled=true \
  --set gateway.name=platform-mesh \
  --set gateway.namespace=gateway-system \
  --set gateway.baseDomain="${base_domain}" \
  --set gateway.port=443 \
  --set kcp.frontProxyPort=443 \
  --set certificates.selfSigned.enabled=true \
  --set-string ocm.version="${platform_mesh_version}" \
  --wait \
  --timeout 15m
```

## 5. Wait for Platform Mesh

```shell
kubectl wait --namespace platform-mesh-system \
  --for=condition=Ready platformmeshes/platform-mesh \
  --timeout=30m

kubectl --namespace platform-mesh-system get listenerset platform-mesh
```

The `ListenerSet` reports `Accepted` and `Programmed`, and the Service of the Envoy proxy
exposes port 443 next to port 80. Open `https://${base_domain}`.
