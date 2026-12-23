{{/*
parentRefs of a Gateway API route: the given parentRefs, or else the
ListenerSet of the infra chart, named by exposure.listenerSet.
Usage: {{ include "common.gateway.parentRefs" (dict "context" $ "parentRefs" .Values.gatewayApi.httpRoute.parentRefs) }}
Optional: "sectionName" pins the route to one listener of that ListenerSet.
*/}}
{{- define "common.gateway.parentRefs" -}}
{{- with .parentRefs -}}
{{- toYaml . -}}
{{- else -}}
{{- $exposure := .context.Values.exposure | default dict -}}
{{- $listenerSet := $exposure.listenerSet | default dict -}}
- group: gateway.networking.k8s.io
  kind: ListenerSet
  name: {{ $listenerSet.name | default "platform-mesh" }}
  {{- with $listenerSet.namespace }}
  namespace: {{ . }}
  {{- end }}
  {{- with $.sectionName }}
  sectionName: {{ . }}
  {{- end }}
{{- end -}}
{{- end -}}
