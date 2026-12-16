package helm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"text/template"

	"go.yaml.in/yaml/v4"
)

type object = map[string]any

var bounds = object{
	"requests": object{"cpu": "100m", "memory": "128Mi"},
	"limits":   object{"cpu": "500m", "memory": "256Mi"},
}

func imageFor(role string) string {
	digit := map[string]string{"api": "a", "worker": "b"}[role]
	return "fixture.invalid/" + role + "@sha256:" + strings.Repeat(digit, 64)
}

// This fixture admits exactly one values profile. No schema evaluator or
// provider is bundled. Verify the complete closed schema against that profile.
func closedSchema(value any) object {
	switch v := value.(type) {
	case object:
		props := object{}
		var keys []string
		for key, child := range v {
			keys = append(keys, key)
			props[key] = closedSchema(child)
		}
		sort.Strings(keys)
		return object{"type": "object", "properties": props, "additionalProperties": false, "required": keys}
	case bool:
		return object{"type": "boolean", "enum": []any{v}}
	case int:
		return object{"type": "integer", "enum": []any{v}}
	default:
		return object{"type": "string", "enum": []any{v}}
	}
}

func fixtureValues(files fs.FS) (object, error) {
	expected := object{
		"installID": "synthetic", "offline": true, "maxWorkers": 4, "resources": bounds,
		"roles": object{
			"api":    object{"image": imageFor("api"), "secretRef": "synthetic-api"},
			"worker": object{"image": imageFor("worker"), "secretRef": "synthetic-worker"},
		},
		"stores": object{"ledger": "synthetic-ledger-ha", "search": "synthetic-search", "analytics": "synthetic-analytics", "evidence": "synthetic-evidence"},
	}
	raw, err := fs.ReadFile(files, "values.yaml")
	if err != nil {
		return nil, err
	}
	var values object
	d := yaml.NewDecoder(bytes.NewReader(raw))
	if err := d.Decode(&values); err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(values, expected) || d.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("unexpected fixture values")
	}
	schema := closedSchema(expected)
	schema["$schema"] = "http://json-schema.org/draft-07/schema#"
	want, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	raw, err = fs.ReadFile(files, "values.schema.json")
	if err != nil {
		return nil, err
	}
	var parsed object
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	got, err := json.Marshal(parsed)
	if err != nil || !bytes.Equal(got, want) {
		return nil, fmt.Errorf("values schema must require every key and close every object")
	}
	return values, nil
}

func fixtureFS(t *testing.T) fs.FS {
	t.Helper()
	info, err := os.Lstat("fartex")
	if err != nil || !info.IsDir() {
		t.Fatal("expected chart directory")
	}
	return os.DirFS("fartex")
}

func validPackage(files fs.FS) bool {
	layout := map[string][]string{
		".":         {"Chart.yaml", "templates", "values.schema.json", "values.yaml"},
		"templates": {"_helpers.tpl", "api.yaml", "ledger.yaml", "security.yaml", "services.yaml", "storage.yaml", "workers.yaml"},
	}
	for _, dir := range []string{".", "templates"} {
		names := layout[dir]
		entries, err := fs.ReadDir(files, dir)
		if err != nil || len(entries) != len(names) {
			return false
		}
		for i, entry := range entries {
			var mode fs.FileMode
			if names[i] == "templates" {
				mode = fs.ModeDir
			}
			if entry.Name() != names[i] || entry.Type() != mode {
				return false
			}
		}
	}
	raw, err := fs.ReadFile(files, "Chart.yaml")
	if err != nil {
		return false
	}
	want := object{
		"apiVersion": "v2", "name": "fartex", "version": "0.0.0-fixture", "type": "application",
		"description": "Synthetic offline Cluster fixture only (provisional, awaiting owner)",
	}
	var got object
	d := yaml.NewDecoder(bytes.NewReader(raw))
	return d.Decode(&got) == nil && reflect.DeepEqual(got, want) && d.Decode(new(any)) == io.EOF
}

// Exercise the Go template subset used here, without emulating a Helm install.
func renderChart(files fs.FS) (string, error) {
	if !validPackage(files) {
		return "", fmt.Errorf("unexpected chart package or metadata")
	}
	values, err := fixtureValues(files)
	if err != nil {
		return "", fmt.Errorf("unexpected chart values or schema")
	}
	ctx := object{"Values": values, "Release": object{"Name": "fixture", "Namespace": "fixture"}}
	tpl, err := template.New("fixture").Option("missingkey=error").ParseFS(files, "templates/*")
	if err != nil {
		return "", fmt.Errorf("invalid chart template")
	}
	entries, err := fs.ReadDir(files, "templates")
	if err != nil {
		return "", fmt.Errorf("unreadable chart templates")
	}
	var out bytes.Buffer
	for _, entry := range entries {
		if entry.Name() == "_helpers.tpl" {
			continue
		}
		var b bytes.Buffer
		if err := tpl.ExecuteTemplate(&b, entry.Name(), ctx); err != nil {
			return "", fmt.Errorf("chart rendering failed")
		}
		out.WriteString("---\n")
		out.WriteString(strings.TrimPrefix(strings.TrimSpace(b.String()), "---\n"))
		out.WriteByte('\n')
	}
	return out.String(), nil
}

func labels() object {
	return object{"app.kubernetes.io/instance": "fixture", "fartex.io/install": "synthetic"}
}

func selector(role string) object {
	m := labels()
	m["app.kubernetes.io/component"] = role
	return m
}

func workload(role string) object {
	env := []any{object{"name": "ROLE_CREDENTIAL", "valueFrom": object{"secretKeyRef": object{"name": "synthetic-" + role, "key": "credential"}}}}
	for _, key := range []string{"ledger", "evidence", "search", "analytics"} {
		name, field := "fixture-storage", key
		if key == "ledger" {
			name, field = "fixture-ledger", "provider"
		}
		ref := object{"name": name, "key": field}
		env = append(env, object{"name": strings.ToUpper(key) + "_REF", "valueFrom": object{"configMapKeyRef": ref}})
	}
	container := object{
		"name": role, "image": imageFor(role), "imagePullPolicy": "Never",
		"resources": bounds, "env": env,
		"securityContext": object{
			"privileged": false, "allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true,
			"capabilities": object{"drop": []any{"ALL"}},
		},
	}
	if role == "api" {
		container["ports"] = []any{object{"containerPort": 8443, "protocol": "TCP"}}
	}
	pod := object{
		"serviceAccountName": "fixture-" + role, "automountServiceAccountToken": false, "enableServiceLinks": false,
		"securityContext": object{"runAsNonRoot": true, "runAsUser": 10001, "seccompProfile": object{"type": "RuntimeDefault"}},
		"containers":      []any{container},
	}
	return object{
		"replicas": 2, "selector": object{"matchLabels": selector(role)},
		"template": object{"metadata": object{"labels": selector(role)}, "spec": pod},
	}
}

// Match complete decoded objects so extra fields, sidecars, host access,
// unexpected kinds and duplicate objects all fail closed.
func checkManifest(rendered string) error {
	want := map[string]object{}
	add := func(version, kind, name, field string, value any) {
		name = "fixture-" + name
		want[kind+"/"+name] = object{
			"apiVersion": version, "kind": kind, field: value,
			"metadata": object{"name": name, "namespace": "fixture", "labels": labels()},
		}
	}
	for _, role := range []string{"api", "worker"} {
		add("v1", "ServiceAccount", role, "automountServiceAccountToken", false)
		add("apps/v1", "Deployment", role, "spec", workload(role))
	}
	add("v1", "ConfigMap", "ledger", "data", object{"provider": "synthetic-ledger-ha"})
	add("v1", "ConfigMap", "storage", "data", object{"evidence": "synthetic-evidence", "search": "synthetic-search", "analytics": "synthetic-analytics"})
	add("v1", "Service", "api", "spec", object{
		"type": "ClusterIP", "selector": selector("api"),
		"ports": []any{object{"port": 443, "targetPort": 8443, "protocol": "TCP"}},
	})
	add("networking.k8s.io/v1", "NetworkPolicy", "isolate", "spec", object{
		"podSelector": object{"matchLabels": labels()}, "policyTypes": []any{"Ingress", "Egress"},
		"ingress": []any{}, "egress": []any{},
	})
	add("autoscaling/v2", "HorizontalPodAutoscaler", "worker", "spec", object{
		"scaleTargetRef": object{"apiVersion": "apps/v1", "kind": "Deployment", "name": "fixture-worker"},
		"minReplicas":    2, "maxReplicas": 4,
		"metrics": []any{object{"type": "Resource", "resource": object{
			"name": "cpu", "target": object{"type": "Utilization", "averageUtilization": 70},
		}}},
	})
	d := yaml.NewDecoder(strings.NewReader(rendered))
	for {
		var doc object
		err := d.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid rendered document")
		}
		meta, _ := doc["metadata"].(object)
		id := fmt.Sprintf("%v/%v", doc["kind"], meta["name"])
		if want[id] == nil || !reflect.DeepEqual(want[id], doc) {
			return fmt.Errorf("unexpected or changed object")
		}
		delete(want, id)
	}
	if len(want) != 0 {
		return fmt.Errorf("missing %d objects", len(want))
	}
	return nil
}
