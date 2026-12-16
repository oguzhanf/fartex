package launcher

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"testing"
)

func TestM8ClusterRejectsUnqualifiedTarget(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	target := ClusterTarget{Context: "ctx", ClusterID: "cluster", Namespace: "ns", Release: "release", InstallID: "install", NamespaceUID: "uid"}
	rendered := []byte("synthetic rendered fixture")
	render := clusterFixture{Target: target, Owner: "install", APIImage: "fixture.invalid/api@sha256:" + strings.Repeat("a", 64), WorkerImage: "fixture.invalid/worker@sha256:" + strings.Repeat("b", 64), APIReplicas: 2, MaxWorkers: 4, Migration: 4, RenderSHA256: sha256.Sum256(rendered)}
	for _, mode := range []string{"accepted", "context", "cluster", "namespace", "uid", "release", "install", "unsigned", "tampered", "tag", "admin", "ingress", "owner", "scale", "rollback", "pin", "worker pin", "role", "registry", "api replicas", "render changed", "zero digest"} {
		t.Run(mode, func(t *testing.T) {
			now, chart := target, render
			observed := sha256.Sum256(rendered)
			switch mode {
			case "context":
				now.Context = "other"
			case "cluster":
				now.ClusterID = "other"
			case "namespace":
				now.Namespace = "other"
			case "uid":
				now.NamespaceUID = "other"
			case "release":
				now.Release = "other"
			case "install":
				now.InstallID = "other"
			case "tag":
				chart.APIImage = "fixture.invalid/api:latest"
			case "pin":
				chart.APIImage = "fixture.invalid/api@sha256:" + strings.Repeat("b", 64)
			case "worker pin":
				chart.WorkerImage = "fixture.invalid/worker@sha256:" + strings.Repeat("a", 64)
			case "role":
				chart.APIImage = chart.WorkerImage
			case "registry":
				chart.APIImage = "local/api@sha256:" + strings.Repeat("a", 64)
			case "api replicas":
				chart.APIReplicas = 3
			case "render changed":
				observed = sha256.Sum256(append([]byte("changed"), rendered...))
			case "zero digest":
				observed = [32]byte{}
				chart.RenderSHA256 = observed
			case "admin":
				chart.ClusterAdmin = true
			case "ingress":
				chart.Ingress = true
			case "owner":
				chart.Owner = "shared"
			case "scale":
				chart.MaxWorkers = 5
			case "rollback":
				chart.Migration = 3
			}
			sig := ed25519.Sign(key, chart.payload())
			if mode == "unsigned" {
				sig = nil
			}
			if mode == "tampered" {
				chart.RenderSHA256 = sha256.Sum256([]byte("substitution"))
				observed = chart.RenderSHA256
			}
			if err := chart.check(now, pub, sig, 4, observed); (err == nil) != (mode == "accepted") {
				t.Fatalf("qualification: %v", err)
			}
		})
	}
}

func TestM8ClusterFailsClosedOnStaleLeader(t *testing.T) {
	var ledger fixtureLedger
	first, err := ledger.acquire("node1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.write(first, 11, "op1", "one"); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.acquire("node2", 11); err == nil {
		t.Fatal("overlapping lease")
	}
	ledger.partitioned = true
	if ledger.write(first, 12, "op2", "two") == nil {
		t.Fatal("partition accepted")
	}
	ledger.partitioned = false
	if ledger.write(first, first.until, "op2", "two") == nil {
		t.Fatal("expired lease")
	}
	second, err := ledger.acquire("node2", first.until)
	if err != nil || second.epoch <= first.epoch {
		t.Fatal("failover", err)
	}
	stale := first
	stale.until = second.until
	if ledger.write(stale, first.until, "op2", "two") == nil {
		t.Fatal("old leader")
	}
	stale = second
	stale.epoch--
	if ledger.write(stale, first.until, "op2", "two") == nil {
		t.Fatal("stale epoch")
	}
	if ledger.write(second, first.until, "op1", "one") != nil || ledger.write(second, first.until, "op1", "other") == nil || len(ledger.committed) != 1 || ledger.committed["op1"] != "one" {
		t.Fatal("retry conflict")
	}
	if ledger.write(second, first.until, "op2", "two") != nil || len(ledger.committed) != 2 {
		t.Fatal("recovery")
	}
}
