{{/*
common.initContainer renders the init container with which a component
installs its own objects into kcp (its "init" command) before it starts. It
runs with the kcp kubeconfig the component runs with: the one the
platform-mesh-operator hands it (componentsInit), admin of the component's
workspace and of nothing else.

Usage, as an item of initContainers:
  {{- include "common.initContainer" (dict "context" . "kubeconfig" "/api-kubeconfig/kubeconfig" "mounts" (list (dict "name" "external-api-server" "mountPath" "/api-kubeconfig"))) | nindent 6 }}

kubeconfig is the path of the kcp kubeconfig in the container, mounts the
volumes of the pod to mount (read-only), args further arguments.
*/}}
{{- define "common.initContainer" }}
{{- $ := .context }}
- name: init
  image: {{ include "common.image" $ }}
  {{- include "common.imagePullPolicy" $ | indent 2 }}
  {{- include "common.container.securityContext" $ | indent 2 }}
  args:
    - init
    - --init-kubeconfig={{ .kubeconfig }}
    {{- range .args }}
    - {{ . | quote }}
    {{- end }}
  volumeMounts:
    {{- range .mounts }}
    - name: {{ .name }}
      mountPath: {{ .mountPath }}
      readOnly: true
    {{- end }}
{{- end }}
