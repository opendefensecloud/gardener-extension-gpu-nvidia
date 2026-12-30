{{- /*
SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
SPDX-License-Identifier: Apache-2.0
*/ -}}

{{- /* Gardener's library expects this name for the Service, and we use it for all other objects too. */ -}}
{{- define "name" -}}
gardener-extension-gpu-nvidia
{{- end -}}

{{- define "labels" -}}
app.kubernetes.io/name: {{ include "name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- /* The port of the health checks. */ -}}
{{- define "healthPort" -}}
8081
{{- end -}}
