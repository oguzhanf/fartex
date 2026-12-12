package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHealthcheckPassesTheHostCheck(t *testing.T) {
	server := NewServer(stubDatabase{schemaVersion: 1}, "", time.Now())
	server.MarkMigrationsApplied(1)
	srv := httptest.NewServer(server)
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if err := Healthcheck(context.Background(), "0.0.0.0:"+port); err != nil {
		t.Fatalf("the in-container healthcheck must pass the host check: %v", err)
	}
}

func TestHealthcheckProbesReadyz(t *testing.T) {
	status := http.StatusOK
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(status)
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	listen := "0.0.0.0:" + port

	if err := Healthcheck(context.Background(), listen); err != nil {
		t.Fatalf("ready server reported unhealthy: %v", err)
	}
	if gotPath != "/readyz" {
		t.Fatalf("probed %q, want /readyz", gotPath)
	}
	status = http.StatusServiceUnavailable
	if err := Healthcheck(context.Background(), listen); err == nil {
		t.Fatal("503 from /readyz must be unhealthy")
	}
	srv.Close()
	if err := Healthcheck(context.Background(), listen); err == nil {
		t.Fatal("closed port must be unhealthy")
	}
}
