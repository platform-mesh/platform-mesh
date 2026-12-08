{{- define "kcp-mcp-vw.labels" -}}
app: kcp-mcp-vw
app.kubernetes.io/name: kcp-mcp-vw
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end }}
