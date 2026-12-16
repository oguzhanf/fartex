package helm

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

func TestM8ClusterChartInputs(t *testing.T) {
	base, _, err := chartSnapshot(fixtureFS(t))
	if err != nil {
		t.Fatal("unable to copy fixture")
	}
	if _, err := renderChart(base); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct{ name, path, from, to string }{
		{"dependencies", "Chart.yaml", "", "dependencies: [{name: injected}]\n"},
		{"metadata", "Chart.yaml", "name: fartex", "name: injected"},
		{"unexpected", "extra.yaml", "", "injected"},
		{"crd", "crds/extra.yaml", "", "kind: CustomResourceDefinition"},
		{"subchart", "charts/nested/Chart.yaml", "", "name: injected"},
		{"link", "templates/api.yaml", "", "injected"},
		{"literal", "values.yaml", "secretRef: synthetic-api", "password: injected"},
		{"extra-key", "values.yaml", "", "extra: injected\n"},
		{"open-schema", "values.schema.json", `"additionalProperties": false`, `"additionalProperties": true`},
	} {
		t.Run(m.name, func(t *testing.T) {
			files := fstest.MapFS{}
			for name, f := range base {
				files[name] = f
			}
			var data string
			if file := files[m.path]; file != nil {
				data = string(file.Data)
			}
			data = strings.Replace(data, m.from, m.to, 1)
			files[m.path] = &fstest.MapFile{Data: []byte(data)}
			if m.name == "link" {
				files[m.path].Mode = fs.ModeSymlink
			}
			if _, err := renderChart(files); err == nil || strings.Contains(err.Error(), "injected") {
				t.Fatal("expected redacted rejection")
			}
		})
	}
}

func TestM8ClusterChart(t *testing.T) {
	rendered, err := renderChart(fixtureFS(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkManifest(rendered); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct{ name, from, to string }{
		{"tag", "@sha256:", ":latest-"},
		{"pull", "imagePullPolicy: Never", "imagePullPolicy: Always"},
		{"namespace", "namespace: fixture", "namespace: default"},
		{"owner", "fartex.io/install: synthetic", "fartex.io/install: foreign"},
		{"token", "automountServiceAccountToken: false", "automountServiceAccountToken: true"},
		{"escalation", "allowPrivilegeEscalation: false", "allowPrivilegeEscalation: true"},
		{"write", "readOnlyRootFilesystem: true", "readOnlyRootFilesystem: false"},
		{"root", "runAsNonRoot: true", "runAsNonRoot: false"},
		{"privilege", "privileged: false", "privileged: true"},
		{"host", "containers:", "hostNetwork: true\n      containers:"},
		{"socket", "containers:", "volumes: [{name: engine, hostPath: {path: /var/run/docker.sock}}]\n      containers:"},
		{"port", "containerPort: 8443", "containerPort: 9000"},
		{"extra-port", "containerPort: 8443", "containerPort: 8443, hostPort: 8443"},
		{"external", "type: ClusterIP", "type: NodePort"},
		{"resource", "256Mi", "32Gi"},
		{"limits", "limits:", "unlimited:"},
		{"replicas", "maxReplicas: 4", "maxReplicas: 400"},
		{"literal", "valueFrom:", "value: injected\n              valueFrom:"},
		{"identity", "secretKeyRef: {name: synthetic-api", "secretKeyRef: {name: synthetic-worker"},
		{"egress", "egress: []", "egress: [{}]"},
		{"ingress", "ingress: []", "ingress: [{}]"},
		{"policy", "kind: NetworkPolicy", "kind: ConfigMap"},
		{"binding", "", "---\nkind: ClusterRoleBinding\n"},
		{"secret", "", "---\nkind: Secret\n"},
		{"duplicate", "", rendered},
	} {
		t.Run(m.name, func(t *testing.T) {
			changed := strings.Replace(rendered, m.from, m.to, 1)
			if changed == rendered {
				t.Fatal("mutation did not apply")
			}
			if err := checkManifest(changed); err == nil {
				t.Fatal("accepted changed manifest")
			}
		})
	}
}
