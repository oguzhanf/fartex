package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM6ContainmentHTTPCommands(t *testing.T) {
	for _, tc := range []struct {
		name, media, body string
		want              bool
	}{
		{"normal", "application/json", `{"phase":"stop"}`, true},
		{"size limit", "application/json", "{}" + strings.Repeat(" ", 16382), true},
		{"oversize", "application/json", "{}" + strings.Repeat(" ", 16383), false},
		{"media", "text/plain", "{}", false},
		{"wrong type", "application/json", `{"phase":42}`, false},
		{"null", "application/json", `{"phase":null}`, false},
		{"depth", "application/json", `{"target":{"other":{}}}`, false},
		{"array limit", "application/json", `{"ids":[` + strings.Repeat(`"x",`, 63) + `"x"]}`, true},
		{"long array", "application/json", `{"ids":[` + strings.Repeat(`"x",`, 64) + `"x"]}`, false},
		{"duplicate", "application/json", `{"phase":"stop","\u0070hase":"stop"}`, false},
		{"capital", "application/json", `{"Phase":"stop"}`, false},
		{"folded alias", "application/json", `{"phase":"stop","pha\u017fe":"rearm"}`, false},
		{"nested alias", "application/json", `{"target":{"phaſe":"stop"}}`, false},
		{"non-ASCII", "application/json", `{"target":{"é":"stop"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.media)
			var in struct {
				Phase  string         `json:"phase"`
				Target map[string]any `json:"target"`
				IDs    []string       `json:"ids"`
			}
			if containmentBody(httptest.NewRecorder(), r, &in) != tc.want {
				t.Errorf("want accepted=%t", tc.want)
			}
		})
	}
}

func TestM6ContainmentHTTPFailures(t *testing.T) {
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(old)
	for _, tc := range []struct {
		err  error
		want int
		code string
	}{
		{ledger.ErrNotFound, 404, "not_found"},
		{reach.ErrContainmentDenied, 409, "containment_conflict"},
		{ledger.ErrContainmentConflict, 409, "containment_conflict"},
		{ledger.ErrContainmentBusy, 409, "containment_conflict"},
		{context.Canceled, 503, "unavailable"},
		{context.DeadlineExceeded, 503, "unavailable"},
		{errors.New("signer private-error"), 503, "unavailable"},
		{&pgconn.PgError{Code: "08006", Message: "private-error"}, 503, "unavailable"},
	} {
		output.Reset()
		w := httptest.NewRecorder()
		containmentFailure(w, "decision", fmt.Errorf("private-error: %w", tc.err))
		body := decodeJSON(t, w)
		if w.Code != tc.want || body["error"] != tc.code || strings.Contains(w.Body.String()+output.String(), "private-error") {
			t.Errorf("%T gave %d %v log %q", tc.err, w.Code, body, output.String())
		}
		if tc.want == 503 && (!strings.Contains(output.String(), "containment_unavailable operation=decision category=") || body["message"] != "Containment authority is unavailable.") {
			t.Errorf("missing bounded diagnostic for %T", tc.err)
		}
	}
}
