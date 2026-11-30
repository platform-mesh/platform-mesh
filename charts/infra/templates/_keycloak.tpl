{{- define "infra.keycloak.sharedDatabase" -}}
{{- $host := .Values.keycloak.operator.db.host -}}
{{- $cnpgHost := printf "%s-rw" .Values.cnpg.cluster.name -}}
{{- $localNames := list $cnpgHost (printf "%s.%s" $cnpgHost .Release.Namespace) (printf "%s.%s.svc" $cnpgHost .Release.Namespace) -}}
{{- and .Values.cnpg.enabled (or (has $host $localNames) (hasPrefix (printf "%s.%s.svc." $cnpgHost .Release.Namespace) $host)) -}}
{{- end -}}

{{- define "infra.keycloak.adminSecret" -}}
{{- if .Values.keycloak.operator.admin.existingSecret -}}
  {{- if .Values.keycloak.operator.admin.password -}}{{- fail "admin.existingSecret and admin.password cannot be used together" -}}{{- end -}}
  {{- .Values.keycloak.operator.admin.existingSecret -}}
{{- else if .Values.keycloak.operator.admin.password -}}
  keycloak-admin
{{- else -}}
  keycloak-initial-admin
{{- end -}}
{{- end -}}

{{- define "infra.keycloak.databaseSecret" -}}
{{- if .Values.keycloak.operator.db.existingSecret -}}
  {{- if .Values.keycloak.operator.db.password -}}{{- fail "db.existingSecret and db.password cannot be used together" -}}{{- end -}}
  {{- .Values.keycloak.operator.db.existingSecret -}}
{{- else if .Values.keycloak.operator.db.password -}}
  keycloak-db-credentials
{{- else if eq (include "infra.keycloak.sharedDatabase" .) "true" -}}
  {{- default "cnpg-keycloak-user" .Values.cnpg.roles.keycloak.existingSecret -}}
{{- else -}}
  {{- fail "keycloak.operator.db.existingSecret or db.password is required for an external database" -}}
{{- end -}}
{{- end -}}
