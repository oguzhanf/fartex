package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/safetext"
)

const (
	maxModelStatusBytes     = 64 << 10
	modelSubscriptionNotice = "Only API credentials work. A consumer or team chat subscription cannot be used."
	modelConnectHint        = "To connect a model, run: fartex model set"
)

type modelView struct {
	Configured         bool                   `json:"configured"`
	Family             *string                `json:"family"`
	Model              *string                `json:"model"`
	Host               *string                `json:"host"`
	StaysOnNetwork     bool                   `json:"stays_on_network"`
	DataNotice         string                 `json:"data_notice"`
	Qualification      modelQualificationView `json:"qualification"`
	SubscriptionNotice string                 `json:"subscription_notice"`
	ConnectHint        *string                `json:"connect_hint"`
	Label              string                 `json:"label"`
}

type modelQualificationView struct {
	State     string   `json:"state"`
	Label     string   `json:"label"`
	Limits    []string `json:"limits"`
	Reasons   []string `json:"reasons"`
	CheckedAt *string  `json:"checked_at"`
}

type modelStatusFile struct {
	Version       int             `json:"version"`
	Family        string          `json:"family"`
	Model         string          `json:"model"`
	BaseHost      string          `json:"base_host"`
	Local         *bool           `json:"local"`
	SetAt         string          `json:"set_at"`
	Qualification json.RawMessage `json:"qualification"`
}

type modelQualificationFile struct {
	Status       string   `json:"status"`
	Limits       []string `json:"limits"`
	Reasons      []string `json:"reasons"`
	Inconclusive *bool    `json:"inconclusive"`
	CheckedAt    string   `json:"checked_at"`
}

// modelResponse is GET /api/v1/model: the model status of the launcher's file, and
// the health of the gateway as the investigator service last found it.
type modelResponse struct {
	modelView
	Gateway gatewayView `json:"gateway"`
}

// gatewayView says whether the gateway could be reached at the last probe. The api
// container cannot reach the gateway by design, so it does not probe: the
// investigator service does, and writes a heartbeat to the ledger. State is
// "reachable" or "unreachable" for a heartbeat that is fresh, and "unknown" for no
// heartbeat, a heartbeat older than three probe intervals, or a ledger that cannot
// be read. CheckedAt is the time of the last probe, or null when there is none.
type gatewayView struct {
	State     string  `json:"state"`
	CheckedAt *string `json:"checked_at"`
}

func (s *Server) getModel(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, modelResponse{modelView: readModelStatus(s.backend.ModelStatusDir), Gateway: s.readGatewayHealth(r.Context())})
}

func (s *Server) readGatewayHealth(ctx context.Context) gatewayView {
	unknown := gatewayView{State: ledger.HealthUnknown}
	if s.backend.Ledger == nil {
		return unknown
	}
	ctx, cancel := context.WithTimeout(ctx, databaseCheckTimeout)
	defer cancel()
	health, err := s.backend.Ledger.GatewayHealth(ctx)
	if err != nil {
		return unknown
	}
	view := gatewayView{State: health.State}
	if health.CheckedAt != nil {
		checked := health.CheckedAt.UTC().Format(time.RFC3339)
		view.CheckedAt = &checked
	}
	return view
}

func readModelStatus(dir string) modelView {
	hint := modelConnectHint
	view := modelView{
		Label:              "not configured",
		DataNotice:         "No model is connected, so no case data leaves this deployment.",
		Qualification:      modelQualificationView{State: "not_checked", Label: "not checked", Limits: []string{}, Reasons: []string{}},
		SubscriptionNotice: modelSubscriptionNotice,
		ConnectHint:        &hint,
	}
	data := modelStatusBytes(dir)
	var file modelStatusFile
	if !decodeModelStatusJSON(data, &file, "version", "family", "model", "base_host", "local", "set_at", "qualification") ||
		file.Version != 1 || (file.Family != "anthropic" && file.Family != "openai_compatible") ||
		strings.TrimSpace(file.Model) == "" || !validModelHost(file.BaseHost) || file.Local == nil ||
		!validModelTime(file.SetAt) {
		return view
	}

	model, host, family := showText(file.Model), showText(file.BaseHost), showText(file.Family)
	label := model
	if !bytes.Equal(file.Qualification, []byte("null")) {
		var check modelQualificationFile
		if !decodeModelStatusJSON(file.Qualification, &check, "status", "limits", "reasons", "inconclusive", "checked_at") ||
			check.Inconclusive == nil || !validModelTime(check.CheckedAt) ||
			!validModelTextList(check.Limits) || !validModelTextList(check.Reasons) {
			return view
		}
		var qualificationLabel string
		switch check.Status {
		case "qualified":
			qualificationLabel = "qualified"
		case "qualified_with_limits":
			qualificationLabel = "qualified with limits"
		case "not_qualified":
			qualificationLabel = "not qualified"
		default:
			return view
		}
		label += " (" + qualificationLabel + ")"
		state := showText(check.Status)
		if *check.Inconclusive {
			state, qualificationLabel = "inconclusive", "inconclusive"
		}
		for i, limit := range check.Limits {
			check.Limits[i] = showQualificationProse(limit)
		}
		for i, reason := range check.Reasons {
			check.Reasons[i] = showQualificationProse(reason)
		}
		view.Qualification = modelQualificationView{
			State: state, Label: qualificationLabel, Limits: check.Limits, Reasons: check.Reasons,
			CheckedAt: showTextPtr(&check.CheckedAt),
		}
	}

	view.Configured, view.Label, view.ConnectHint = true, label, nil
	view.Family, view.Model, view.Host = &family, &model, &host
	view.StaysOnNetwork = *file.Local
	view.DataNotice = "Case data is sent to " + host + "."
	if view.StaysOnNetwork {
		view.DataNotice = "Case data stays on this network (" + host + ")."
	}
	return view
}

func showQualificationProse(s string) string {
	return safetext.EscapeProse(safetext.Clean(s, maxModelStatusBytes))
}

func modelStatusBytes(dir string) []byte {
	if dir == "" {
		return nil
	}
	dir = filepath.Clean(dir)
	expectedDir, err := os.Lstat(dir)
	if err != nil || !expectedDir.IsDir() {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer root.Close()
	openedDir, err := root.Stat(".")
	if err != nil || !os.SameFile(expectedDir, openedDir) {
		return nil
	}

	const name = "status.json"
	expected, err := root.Lstat(name)
	if err != nil || !expected.Mode().IsRegular() || expected.Size() > maxModelStatusBytes {
		return nil
	}
	file, err := root.Open(name)
	if err != nil {
		return nil
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(expected, opened) {
		return nil
	}
	// Root contains resolution. Check the name again before reading the opened file.
	current, err := root.Lstat(name)
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(current, opened) {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(file, maxModelStatusBytes+1))
	if err != nil || len(data) > maxModelStatusBytes {
		return nil
	}
	return data
}

// Require exact field names once each. The typed decoder checks the values.
func decodeModelStatusJSON(data []byte, dst any, fields ...string) bool {
	if !utf8.Valid(data) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return false
	}
	dec = json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	remaining := make(map[string]bool, len(fields))
	for _, field := range fields {
		remaining[field] = true
	}
	for dec.More() {
		token, err := dec.Token()
		key, _ := token.(string)
		if err != nil || !remaining[key] {
			return false
		}
		delete(remaining, key)
		if dec.Decode(new(json.RawMessage)) != nil {
			return false
		}
	}
	return len(remaining) == 0
}

var (
	modelDNSLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	modelTime     = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)
)

func validModelTime(value string) bool {
	if !modelTime.MatchString(value) {
		return false
	}
	_, err := time.Parse(time.RFC3339, value)
	return err == nil
}

func validModelTextList(items []string) bool {
	if items == nil {
		return false
	}
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			return false
		}
	}
	return true
}

func validModelHost(value string) bool {
	host := value
	bracketed := strings.HasPrefix(value, "[")
	if name, port, err := net.SplitHostPort(value); err == nil {
		if port == "" || strings.IndexFunc(port, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return false
		}
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
		host = name
	} else if bracketed && strings.HasSuffix(value, "]") {
		host = value[1 : len(value)-1]
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && (!bracketed || ip.Is6())
	}
	if bracketed || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(host, "."), ".") {
		if !modelDNSLabel.MatchString(label) {
			return false
		}
	}
	return true
}
