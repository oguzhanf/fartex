package launcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProbeRegistryTreatsAnyAnswerBelow500AsReachable(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   bool
	}{{200, true}, {401, true}, {405, true}, {429, true}, {404, true}, {500, false}, {503, false}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Date", "Sat, 12 Dec 2026 23:00:00 GMT")
			w.WriteHeader(tc.status)
		}))
		ok, date := probeRegistryHost(context.Background(), server.URL)
		server.Close()
		if ok != tc.want {
			t.Errorf("status %d: reachable=%v, want %v", tc.status, ok, tc.want)
		}
		if tc.want && date.IsZero() {
			t.Errorf("status %d: the Date header was not read", tc.status)
		}
	}
}

func TestProbeRegistryNothingListening(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	if ok, _ := probeRegistryHost(context.Background(), url); ok {
		t.Fatal("a closed port must not count as reachable")
	}
}
