{{/*
Arguments shared by every role: the kcp kubeconfig and what the
WorkspaceAuthenticationConfiguration of an organization is built from.
*/}}
{{- define "pm-authentication-operator.authenticationArgs" -}}
{{- if .Values.kubeconfigSecret }}
- --kcp-kubeconfig=/api-kubeconfig/kubeconfig
{{- end }}
{{- with .Values.jwt.userIdClaim }}
- --user-claim={{ . }}
{{- end }}
{{- with .Values.jwt.groupClaim }}
- --group-claim={{ . }}
{{- end }}
{{- with .Values.jwt.additionalAudiences }}
- --additional-audiences={{ join "," . }}
{{- end }}
{{- with .Values.jwt.userPrefix }}
- {{ printf "--user-prefix=%s" . | quote }}
{{- end }}
{{- with .Values.jwt.groupPrefix }}
- {{ printf "--group-prefix=%s" . | quote }}
{{- end }}
{{- if .Values.idp.allowUnverifiedEmails }}
- --development-allow-unverified-emails
{{- end }}
{{- if .Values.requireOrgGroup }}
- --require-org-group
{{- end }}
{{- with .Values.orgGroupPrefix }}
- {{ printf "--org-group-prefix=%s" . | quote }}
{{- end }}
{{- end -}}
