{{- /*
Mutual TLS for the gRPC schema stream between listener and gateway.
*/ -}}

{{- /* "true" when the schema stream uses mutual TLS. */ -}}
{{- define "kggw.grpcTLS.enabled" -}}
{{- if and (eq .Values.schemaHandler.type "grpc") .Values.listener.grpcTLS.enabled -}}
{{- if and (not .Values.listener.grpcTLS.certManager.enabled) (or (not .Values.listener.grpcTLS.existingSecrets.server) (not .Values.listener.grpcTLS.existingSecrets.client)) -}}
{{- fail "listener.grpcTLS: without certManager.enabled, set existingSecrets.server and existingSecrets.client (kubernetes.io/tls secrets with ca.crt), or set listener.grpcTLS.enabled=false" -}}
{{- end -}}
true
{{- end -}}
{{- end -}}

{{- define "kggw.grpcTLS.serverSecret" -}}
{{- .Values.listener.grpcTLS.existingSecrets.server | default (printf "%s-grpc-server-tls" (include "common.entity.name" .)) -}}
{{- end -}}

{{- define "kggw.grpcTLS.clientSecret" -}}
{{- .Values.listener.grpcTLS.existingSecrets.client | default (printf "%s-grpc-client-tls" (include "common.entity.name" .)) -}}
{{- end -}}

{{- /* Arguments of the listener role. */ -}}
{{- define "kggw.grpcTLS.serverArgs" -}}
{{- if include "kggw.grpcTLS.enabled" . }}
- --grpc-server-tls-cert-file=/app/grpc-tls/server/tls.crt
- --grpc-server-tls-key-file=/app/grpc-tls/server/tls.key
- --grpc-server-tls-client-ca-file=/app/grpc-tls/server/ca.crt
{{- end }}
{{- end -}}

{{- /* Arguments of the gateway role. */ -}}
{{- define "kggw.grpcTLS.clientArgs" -}}
{{- if include "kggw.grpcTLS.enabled" . }}
- --grpc-client-tls-cert-file=/app/grpc-tls/client/tls.crt
- --grpc-client-tls-key-file=/app/grpc-tls/client/tls.key
- --grpc-client-tls-ca-file=/app/grpc-tls/client/ca.crt
{{- end }}
{{- end -}}

{{- define "kggw.grpcTLS.serverMount" -}}
{{- if include "kggw.grpcTLS.enabled" . }}
- name: grpc-server-tls
  mountPath: /app/grpc-tls/server
  readOnly: true
{{- end }}
{{- end -}}

{{- define "kggw.grpcTLS.clientMount" -}}
{{- if include "kggw.grpcTLS.enabled" . }}
- name: grpc-client-tls
  mountPath: /app/grpc-tls/client
  readOnly: true
{{- end }}
{{- end -}}

{{- define "kggw.grpcTLS.serverVolume" -}}
{{- if include "kggw.grpcTLS.enabled" . }}
- name: grpc-server-tls
  secret:
    secretName: {{ include "kggw.grpcTLS.serverSecret" . }}
{{- end }}
{{- end -}}

{{- define "kggw.grpcTLS.clientVolume" -}}
{{- if include "kggw.grpcTLS.enabled" . }}
- name: grpc-client-tls
  secret:
    secretName: {{ include "kggw.grpcTLS.clientSecret" . }}
{{- end }}
{{- end -}}
