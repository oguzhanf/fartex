{{- define "fartex.metadata" }}
  namespace: {{ .Release.Namespace }}
  labels:
    app.kubernetes.io/instance: {{ .Release.Name }}
    fartex.io/install: {{ .Values.installID }}
{{- end }}
