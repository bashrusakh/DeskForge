{{/*
Common name/label helpers and the small derivations shared by the templates.
*/}}

{{- define "deskforge.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "deskforge.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "deskforge.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "deskforge.labels" -}}
helm.sh/chart: {{ include "deskforge.chart" . }}
{{ include "deskforge.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: deskforge
{{- end }}

{{- define "deskforge.selectorLabels" -}}
app.kubernetes.io/name: {{ include "deskforge.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "deskforge.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "deskforge.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "deskforge.image" -}}
{{- if .Values.image.digest }}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest }}
{{- else }}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) }}
{{- end }}
{{- end }}

{{- define "deskforge.testImage" -}}
{{- if .Values.tests.image.digest }}
{{- printf "%s@%s" .Values.tests.image.repository .Values.tests.image.digest }}
{{- else }}
{{- printf "%s:%s" .Values.tests.image.repository .Values.tests.image.tag }}
{{- end }}
{{- end }}

{{/*
Announced native endpoints.

Native clients need the TCP/UDP address of the native Service. HTTP hosts
(Ingress host or tls.domain) never describe that path, so they are not used
here. The host comes from endpoints.* or native.service.externalAddress
(loadBalancerIP for type LoadBalancer); in NodePort mode the announced port is
the configured nodePort.
*/}}
{{- define "deskforge.nativeHost" -}}
{{- if .Values.native.service.externalAddress -}}
{{- .Values.native.service.externalAddress -}}
{{- else if eq .Values.native.service.type "LoadBalancer" -}}
{{- .Values.native.service.loadBalancerIP -}}
{{- else if eq .Values.native.service.type "ClusterIP" -}}
{{- printf "%s-native" (include "deskforge.fullname" .) -}}
{{- end -}}
{{- end }}

{{- define "deskforge.idServer" -}}
{{- if .Values.endpoints.idServer -}}
{{- .Values.endpoints.idServer -}}
{{- else -}}
{{- $host := include "deskforge.nativeHost" . -}}
{{- if $host -}}
{{- if eq .Values.native.service.type "NodePort" -}}
{{- $port := .Values.native.service.nodePorts.id -}}
{{- if not $port -}}
{{- fail "native.service.nodePorts.id is required to announce the ID server in NodePort mode; set it or endpoints.idServer" -}}
{{- end -}}
{{- $bare := trimSuffix "]" (trimPrefix "[" $host) -}}
{{- if contains ":" $bare -}}
{{- printf "[%s]:%v" $bare $port -}}
{{- else -}}
{{- printf "%s:%v" $host $port -}}
{{- end -}}
{{- else -}}
{{- $host -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}

{{- define "deskforge.relayServer" -}}
{{- if .Values.endpoints.relayServer -}}
{{- .Values.endpoints.relayServer -}}
{{- else -}}
{{- $host := include "deskforge.nativeHost" . -}}
{{- if $host -}}
{{- if eq .Values.native.service.type "NodePort" -}}
{{- $port := .Values.native.service.nodePorts.relay -}}
{{- if not $port -}}
{{- fail "native.service.nodePorts.relay is required to announce the relay server in NodePort mode; set it or endpoints.relayServer" -}}
{{- end -}}
{{- $bare := trimSuffix "]" (trimPrefix "[" $host) -}}
{{- if contains ":" $bare -}}
{{- printf "[%s]:%v" $bare $port -}}
{{- else -}}
{{- printf "%s:%v" $host $port -}}
{{- end -}}
{{- else -}}
{{- $host -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}

{{- define "deskforge.apiServer" -}}
{{- if .Values.endpoints.apiServer -}}
{{- .Values.endpoints.apiServer -}}
{{- else if eq .Values.tls.mode "builtin" -}}
{{- printf "https://%s" .Values.tls.domain -}}
{{- else -}}
{{- $host := "" -}}
{{- if and .Values.ingress.enabled .Values.ingress.hosts -}}
{{- $host = (first .Values.ingress.hosts).host | default "" -}}
{{- end -}}
{{- if $host -}}
{{- if .Values.ingress.tls -}}
{{- printf "https://%s" $host -}}
{{- else -}}
{{- printf "http://%s" $host -}}
{{- end -}}
{{- else -}}
{{- printf "http://%s-api:21114" (include "deskforge.fullname" .) -}}
{{- end -}}
{{- end -}}
{{- end }}

{{- define "deskforge.publicApiServer" -}}
{{- if .Values.endpoints.publicApiServer -}}
{{- .Values.endpoints.publicApiServer -}}
{{- else -}}
{{- include "deskforge.apiServer" . -}}
{{- end -}}
{{- end }}

{{- define "deskforge.secretName" -}}
{{- if .Values.secrets.existingSecret -}}
{{- .Values.secrets.existingSecret -}}
{{- else -}}
{{- printf "%s-secrets" (include "deskforge.fullname" .) -}}
{{- end -}}
{{- end }}

{{- define "deskforge.apiServiceType" -}}
{{- if .Values.api.service.type -}}
{{- .Values.api.service.type -}}
{{- else if eq .Values.tls.mode "builtin" -}}
LoadBalancer
{{- else -}}
ClusterIP
{{- end -}}
{{- end }}
