package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// Gateway is the only way to the model. The investigator has no other route out.
type Gateway interface {
	Turn(ctx context.Context, req gateway.TurnRequest, timeout time.Duration) (gateway.TurnResult, error)
}

// GatewayError is an error answer of the gateway, or a failure to reach it. It
// holds codes and fixed messages only, never a credential.
type GatewayError struct {
	// Code is the code of the gateway (auth, rate_limited, unavailable, timeout,
	// refused, not_configured, provider_error, bad_request, unauthorized, ...) or
	// gateway_down when the gateway could not be reached.
	Code string
	// Usage is what the provider billed for the failed turn, when the gateway said.
	Usage      *gateway.Usage
	Status     int
	RetryAfter time.Duration
	// The provider selected for this request, if reported by the gateway.
	modelFingerprint string
}

func (e *GatewayError) Error() string {
	return "the model gateway answered " + e.Code + " (status " + strconv.Itoa(e.Status) + ")"
}

// maxResponseBytes bounds what is read from the gateway.
const maxResponseBytes = 16 << 20

// GatewayClient talks to the gateway over HTTP with the shared key.
type GatewayClient struct {
	BaseURL string
	Key     string
	HTTP    *http.Client
}

// NewGatewayClient makes a client with no proxy from the environment and no redirects.
func NewGatewayClient(baseURL, key string) *GatewayClient {
	return &GatewayClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Key:     key,
		HTTP: &http.Client{
			Transport: &http.Transport{Proxy: nil, DisableKeepAlives: false, MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *GatewayClient) TurnScoped(ctx context.Context, req gateway.RoutedTurn, timeout time.Duration) (gateway.TurnResult, error) {
	u, err := gateway.ValidateBaseURL(c.BaseURL, false)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() || u.Path != "" ||
		timeout <= 0 || timeout > gateway.DefaultMaxTimeout || req.Projection.Role != req.Role || req.Projection.Validate() != nil {
		return gateway.TurnResult{}, &GatewayError{Code: "bad_request"}
	}
	// Do not inherit a caller's proxy, redirects or transport for offline turns.
	fixture := NewGatewayClient(c.BaseURL, c.Key)
	defer fixture.HTTP.CloseIdleConnections()
	return fixture.postTurn(ctx, "/v1/turn/scoped", gateway.ScopedFixtureRequest{
		Binding: gateway.FixtureBinding(req.Run, req.Role), Turn: req,
	}, timeout)
}

func (c *GatewayClient) Turn(ctx context.Context, req gateway.TurnRequest, timeout time.Duration) (gateway.TurnResult, error) {
	return c.postTurn(ctx, "/v1/turn", req, timeout)
}

func (c *GatewayClient) postTurn(ctx context.Context, path string, req any, timeout time.Duration) (gateway.TurnResult, error) {
	seconds := int64(math.Ceil(timeout.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(req); err != nil {
		return gateway.TurnResult{}, &GatewayError{Code: "bad_request"}
	}
	// The deadline of the call is a little longer than the deadline the gateway
	// keeps, so the gateway's own answer (a timeout, a rate limit) arrives first.
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second+10*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, &body)
	if err != nil {
		return gateway.TurnResult{}, &GatewayError{Code: "gateway_down"}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set(gateway.GatewayKeyHeader, c.Key)
	httpReq.Header.Set(gateway.TimeoutHeader, strconv.FormatInt(seconds, 10))
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return gateway.TurnResult{}, ctxErr
		}
		// The error text of the transport holds the address and may hold more: it is dropped.
		return gateway.TurnResult{}, &GatewayError{Code: "gateway_down"}
	}
	defer resp.Body.Close()
	fingerprint := resp.Header.Get(gateway.ModelFingerprintHeader)
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return gateway.TurnResult{}, ctxErr
		}
		return gateway.TurnResult{}, &GatewayError{Code: "gateway_down", Status: resp.StatusCode, modelFingerprint: fingerprint}
	}
	if resp.StatusCode != http.StatusOK {
		var payload struct {
			Error struct {
				Code              string         `json:"code"`
				RetryAfterSeconds *int           `json:"retry_after_seconds"`
				Usage             *gateway.Usage `json:"usage"`
			} `json:"error"`
		}
		gerr := &GatewayError{Code: "provider_error", Status: resp.StatusCode, modelFingerprint: fingerprint}
		if json.Unmarshal(data, &payload) == nil && payload.Error.Code != "" {
			gerr.Code = shortCode(payload.Error.Code)
			if u := payload.Error.Usage; u != nil && u.InputTokens >= 0 && u.OutputTokens >= 0 {
				gerr.Usage = u
			}
			if payload.Error.RetryAfterSeconds != nil && *payload.Error.RetryAfterSeconds > 0 {
				gerr.RetryAfter = time.Duration(*payload.Error.RetryAfterSeconds) * time.Second
			}
		}
		return gateway.TurnResult{}, gerr
	}
	var result gateway.TurnResult
	if err := json.Unmarshal(data, &result); err != nil {
		return gateway.TurnResult{}, &GatewayError{Code: "provider_error", Status: resp.StatusCode, modelFingerprint: fingerprint}
	}
	result.ModelFingerprint = fingerprint
	return result, nil
}

// shortCode keeps a code of the gateway to a known shape.
func shortCode(code string) string {
	if len(code) > 40 {
		return "provider_error"
	}
	for _, r := range code {
		if !(r >= 'a' && r <= 'z' || r == '_') {
			return "provider_error"
		}
	}
	return code
}

// GatewayStatus is what the gateway says about itself: whether a model is connected,
// and which one (the provider family and the model id, as the provider configuration
// states them). The gateway sends no address and no credential with it.
type GatewayStatus struct {
	Configured bool   `json:"configured"`
	Family     string `json:"family"`
	Model      string `json:"model"`
	// Only the gateway client and investigator use the fingerprint.
	modelFingerprint string
}

// StatusReader asks the gateway for its status. The client implements it. The
// investigator reads it when a run begins, to record the model of the run, and the
// monitor reads it to learn whether the gateway can be reached.
type StatusReader interface {
	Status(ctx context.Context) (GatewayStatus, error)
}

// maxStatusBytes bounds the status answer. It holds three small fields.
const maxStatusBytes = 4 << 10

// Status reads GET /v1/status. A failure is a *GatewayError with a fixed code
// (gateway_down when the gateway could not be reached, unauthorized for a wrong
// key, and so on); the text of the transport error is dropped, because it holds the
// address.
func (c *GatewayClient) Status(ctx context.Context) (GatewayStatus, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/v1/status", nil)
	if err != nil {
		return GatewayStatus{}, &GatewayError{Code: "gateway_down"}
	}
	httpReq.Header.Set(gateway.GatewayKeyHeader, c.Key)
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return GatewayStatus{}, ctxErr
		}
		return GatewayStatus{}, &GatewayError{Code: "gateway_down"}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxStatusBytes+1))
	if err != nil || len(data) > maxStatusBytes {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return GatewayStatus{}, ctxErr
		}
		return GatewayStatus{}, &GatewayError{Code: "gateway_down", Status: resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK {
		gerr := &GatewayError{Code: "provider_error", Status: resp.StatusCode}
		var payload struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &payload) == nil && payload.Error.Code != "" {
			gerr.Code = shortCode(payload.Error.Code)
		}
		return GatewayStatus{}, gerr
	}
	var status GatewayStatus
	if err := json.Unmarshal(data, &status); err != nil {
		return GatewayStatus{}, &GatewayError{Code: "provider_error", Status: resp.StatusCode}
	}
	status.modelFingerprint = resp.Header.Get(gateway.ModelFingerprintHeader)
	return status, nil
}

var _ StatusReader = (*GatewayClient)(nil)
