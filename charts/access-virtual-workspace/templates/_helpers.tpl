{{- define "access-virtual-workspace.labels" -}}
app: access-virtual-workspace
app.kubernetes.io/name: access-virtual-workspace
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end }}
