package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

const (
	GatewayKeyHeader = "X-Fartex-Gateway-Key"
	// ModelFingerprintHeader identifies the provider selected for an authenticated
	// status or turn request. It carries a configuration hash, or a fixed marker
	// for an anonymous or unconfigured provider.
	ModelFingerprintHeader = "X-Fartex-Model-Fingerprint"
	// TimeoutHeader lets the caller set the deadline of one request, in whole
	// seconds. The deadline covers all retries and cannot pass the ceiling.
	TimeoutHeader = "X-Fartex-Timeout-Seconds"
	// DefaultMaxTimeout is the default ceiling for a caller's deadline. One
	// turn may take minutes.
	DefaultMaxTimeout = 10 * time.Minute
)

const (
	// MinGatewayKeyBytes is the shortest gateway key the gateway accepts.
	MinGatewayKeyBytes = 32

	// defaultAuthFailureDelay slows a client that sends a wrong key.
	defaultAuthFailureDelay = 250 * time.Millisecond

	// A provider answer is held to limits that its own next request would pass.
	maxResultBlocks = maxBlocksPerMessage
	maxResultBytes  = 2 << 20

	stateKeyLabel = "fartex-gateway provider_state v1"
)

type ServerOptions struct {
	// A scoped fixture server is dedicated to one authenticated worker.
	// Its route, role and generation are never selected by a request body.
	FixtureRouter *Router
	FixtureRun    RunReference
	FixtureRole   AgentRole
	// FixtureProjection makes this server projection-only. It has no live
	// provider configuration and never retries an admitted request.
	FixtureProjection FixtureAdmission
	// MaxTimeout is the ceiling for the per-request deadline, and the deadline
	// of a request whose caller sets none. Zero means DefaultMaxTimeout.
	MaxTimeout time.Duration
	Retry      RetryOptions
	// Secrets are the launch-time secrets to redact. The server adds the
	// secrets of the current provider at each request.
	Secrets []string
}

type Server struct {
	fixtureRouter     *Router
	fixtureRun        RunReference
	fixtureRole       AgentRole
	fixtureProjection FixtureAdmission
	registry          *Registry
	keyHash           [sha256.Size]byte
	maxTimeout        time.Duration
	retry             RetryOptions
	secrets           []string
	// authDelay is the pause after a failed authentication.
	authDelay time.Duration
	// stateKey signs provider state. It is derived from the gateway key.
	stateKey []byte
}

// ReadKeyFile reads the gateway key. The file must be a regular file (not a
// link), on Unix not readable by group or others, no larger than
// MaxSecretFileBytes, and the key must hold MinGatewayKeyBytes or more.
func ReadKeyFile(path string) (string, error) {
	return readSecretFile(path, "gateway key", MinGatewayKeyBytes)
}

func NewServer(registry *Registry, keyFile string, options ServerOptions) (*Server, error) {
	if options.FixtureRouter != nil {
		ref := options.FixtureRun
		if registry != nil || options.FixtureProjection != nil || !options.FixtureRole.valid() ||
			!runIDPattern.MatchString(ref.RunID) || !runIDPattern.MatchString(ref.ActorID) ||
			!runIDPattern.MatchString(ref.CaseID) || ref.LeaseGeneration < 1 {
			return nil, errors.New("invalid scoped fixture binding")
		}
	}
	key, err := ReadKeyFile(keyFile)
	if err != nil {
		return nil, err
	}
	if registry == nil {
		registry = NewRegistry(nil)
	}
	if options.MaxTimeout <= 0 {
		options.MaxTimeout = DefaultMaxTimeout
	}
	stateMAC := hmac.New(sha256.New, []byte(key))
	stateMAC.Write([]byte(stateKeyLabel))
	return &Server{
		fixtureRouter:     options.FixtureRouter,
		fixtureRun:        options.FixtureRun,
		fixtureRole:       options.FixtureRole,
		fixtureProjection: options.FixtureProjection,
		registry:          registry,
		keyHash:           sha256.Sum256([]byte(key)),
		maxTimeout:        options.MaxTimeout,
		retry:             options.Retry,
		secrets:           append([]string{key}, options.Secrets...),
		authDelay:         defaultAuthFailureDelay,
		stateKey:          stateMAC.Sum(nil),
	}, nil
}

// secretsFor returns the launch-time secrets plus those of the given provider.
func (s *Server) secretsFor(provider Provider) []string {
	return append(append([]string(nil), s.secrets...), ProviderSecrets(provider)...)
}

// requestTimeout returns the deadline of one request: the caller's value, kept
// within the ceiling, or the ceiling when the caller sets none.
func (s *Server) requestTimeout(r *http.Request) (time.Duration, bool) {
	values := r.Header.Values(TimeoutHeader)
	if len(values) == 0 {
		return s.maxTimeout, true
	}
	if len(values) != 1 {
		return 0, false
	}
	seconds, err := strconv.ParseUint(values[0], 10, 63)
	if err != nil || seconds == 0 {
		return 0, false
	}
	if seconds > uint64(s.maxTimeout/time.Second)+1 {
		return s.maxTimeout, true
	}
	return min(time.Duration(seconds)*time.Second, s.maxTimeout), true
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	values := r.Header.Values(GatewayKeyHeader)
	if len(values) != 1 || !s.authenticated(values[0]) {
		s.delayAfterFailedAuth(r.Context())
		s.writeError(w, http.StatusUnauthorized, "unauthorized", "A valid gateway key is required.")
		return
	}

	var method string
	var handle func(http.ResponseWriter, *http.Request)
	switch {
	case s.fixtureRouter != nil && r.URL.Path == "/v1/turn/scoped":
		method, handle = http.MethodPost, s.handleScopedTurn
	case s.fixtureRouter == nil && r.URL.Path == "/v1/turn":
		method, handle = http.MethodPost, s.handleTurn
	case r.URL.Path == "/v1/status":
		method, handle = http.MethodGet, s.handleStatus
	case s.fixtureRouter == nil && r.URL.Path == "/v1/probe":
		method, handle = http.MethodPost, s.handleProbe
	default:
		s.writeError(w, http.StatusNotFound, "not_found", "The gateway route was not found.")
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		s.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "This method is not allowed on the gateway route.")
		return
	}

	timeout, ok := s.requestTimeout(r)
	if !ok {
		s.writeError(w, http.StatusBadRequest, "bad_request", "The timeout header must hold one whole number of seconds, 1 or more.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	handle(w, r.WithContext(ctx))
}

// FixtureBinding detects a mismatched client assignment even when two
// authorized workers see identical summaries. It grants no authority.
func FixtureBinding(run RunReference, role AgentRole) string {
	b, _ := json.Marshal(struct {
		Run  RunReference
		Role AgentRole
	}{run, role})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type ScopedFixtureRequest struct {
	Binding string     `json:"binding"`
	Turn    RoutedTurn `json:"turn"`
}

func (s *Server) handleScopedTurn(w http.ResponseWriter, r *http.Request) {
	var raw json.RawMessage
	if !s.readJSON(w, r, &raw, false) {
		return
	}
	var in ScopedFixtureRequest
	if err := json.Unmarshal(raw, &in); err != nil || in.Binding != FixtureBinding(s.fixtureRun, s.fixtureRole) {
		s.writeError(w, http.StatusBadRequest, "bad_request", "Invalid assignment.")
		return
	}
	// Reject unknown, duplicate and case-aliased keys throughout the page.
	canonical, err := json.Marshal(in)
	if err != nil || !bytes.Equal(canonical, raw) {
		s.writeError(w, http.StatusBadRequest, "bad_request", "Invalid scoped turn.")
		return
	}
	in.Turn.Run, in.Turn.Role = s.fixtureRun, s.fixtureRole
	// Preserve the shared rate windows, but keep each server's exact secret
	// list local to this request even when several servers share one router.
	router := *s.fixtureRouter
	router.opts.Secrets = append(append([]string(nil), router.opts.Secrets...), s.secrets...)
	out, err := router.generateTurn(r.Context(), in.Turn, true)
	if err != nil {
		code := "unknown"
		var failure RouteFailure
		if errors.As(err, &failure) {
			switch failure.Reason {
			case "refusal", "unavailable", "timeout", "throttled", "authentication", "malformed",
				"unsupported", "cancelled", "budget", "policy", "fallback_complete":
				code = failure.Reason
			}
		}
		s.writeError(w, http.StatusBadGateway, code, "Scoped turn blocked.")
		return
	}
	w.Header().Set(ModelFingerprintHeader, out.ModelFingerprint)
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) authenticated(key string) bool {
	digest := sha256.Sum256([]byte(key))
	return subtle.ConstantTimeCompare(digest[:], s.keyHash[:]) == 1
}

// statusResponse is what the gateway says about itself. Family and model name the
// model that answers turns now, as the provider configuration states them. They
// come from the provider's identity. A caller records them with each run, so a
// run keeps the model that wrote it after the model is changed.
type statusResponse struct {
	Configured bool   `json:"configured"`
	Family     string `json:"family,omitempty"`
	Model      string `json:"model,omitempty"`
}

var (
	statusFamilyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)
	statusModelPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
	fingerprintPattern  = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// reportModel snapshots the configured provider identity for this request and
// sends its fingerprint in a private gateway response header, including on errors
// from the turn. Display names must follow the ledger's model name rules.
func reportModel(w http.ResponseWriter, provider Provider) ProviderIdentity {
	identity, ok := IdentityOf(provider)
	fingerprint := "anonymous"
	switch {
	case provider == nil:
		fingerprint = "unconfigured"
	case ok && fingerprintPattern.MatchString(identity.Fingerprint):
		fingerprint = identity.Fingerprint
	}
	w.Header().Set(ModelFingerprintHeader, fingerprint)
	if !ok || !statusFamilyPattern.MatchString(identity.Family) || !statusModelPattern.MatchString(identity.Model) {
		identity.Family, identity.Model = "", ""
	}
	return identity
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	provider := s.registry.Provider()
	identity := reportModel(w, provider)
	_ = json.NewEncoder(w).Encode(statusResponse{Configured: provider != nil, Family: identity.Family, Model: identity.Model})
}

func (s *Server) handleTurn(w http.ResponseWriter, r *http.Request) {
	provider := s.registry.Provider()
	identity := reportModel(w, provider)
	if provider == nil {
		s.writeNotConfigured(w)
		return
	}
	// The secrets are read now, from the provider that serves this request.
	secrets := s.secretsFor(provider)
	var req TurnRequest
	if !s.readJSON(w, r, &req, false) {
		return
	}
	if err := req.Validate(); err != nil {
		s.writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	binding := providerBinding(provider.Name(), identity.Fingerprint)
	if !s.openProviderState(&req, binding) {
		s.writeError(w, http.StatusBadRequest, "bad_request", "The provider state does not belong to this run.")
		return
	}
	// Evidence and model text may contain anything shaped like a credential. The
	// request check looks only for the exact configured secrets.
	if !safeRequest(req, requestSecrets(secrets)) {
		s.writeError(w, http.StatusBadRequest, "bad_request", "The turn contains a credential.")
		return
	}

	var result TurnResult
	var err error
	if s.fixtureProjection != nil {
		result, err = s.projectedCall(r.Context(), provider, req)
	} else if req.System == projectedSystem {
		s.writeError(w, http.StatusBadRequest, "bad_request", "Projection admission required.")
		return
	} else {
		result, err = RetryProvider(provider, s.retry).GenerateTurn(r.Context(), req)
	}
	if err != nil {
		s.writeProviderError(w, secrets, err)
		return
	}
	billed := &result.Usage
	if !result.Usage.valid() {
		billed = nil
	}
	// Legacy turns cannot request structured output or expose raw provider
	// metadata. Keep those fields behind the scoped route boundary.
	if len(result.StructuredOutput) != 0 || result.RawStopCode != "" {
		s.writeInvalidResult(w, billed)
		return
	}
	switch result.StopReason {
	case StopEnd, StopToolUse, StopMaxTokens, StopRefused, StopFiltered:
	default:
		s.writeInvalidResult(w, billed)
		return
	}
	result.Blocks = append([]Block{}, result.Blocks...)
	result.ProviderRequestID = CleanRequestID(RedactExact(result.ProviderRequestID, secrets...))
	// The model that answered is the model of the provider that served this turn. The
	// provider has no say in it. A caller that compares it from turn to turn sees a
	// gateway that was restarted with another model.
	result.ModelFamily, result.ModelID = identity.Family, identity.Model
	for _, block := range result.Blocks {
		if block.validateResult() != nil {
			s.writeInvalidResult(w, billed)
			return
		}
	}
	if billed == nil || !resultKeepsTheContract(req, result) {
		s.writeInvalidResult(w, billed)
		return
	}
	checked := requestSecrets(secrets)
	for i := range result.Blocks {
		block := &result.Blocks[i]
		block.Text = RedactExact(block.Text, secrets...)
		if !safeBlock(*block, checked) {
			s.writeInvalidResult(w, billed)
			return
		}
		if block.Kind == BlockProviderState {
			if req.RunID == "" {
				s.writeErrorWith(w, secrets, http.StatusBadRequest, errorBody{
					Code: "bad_request", Message: "A turn that gets provider state needs a run_id.", Usage: billed,
				})
				return
			}
			block.State = s.sealProviderState(req.RunID, binding, block.State)
		}
	}
	data, err := marshalTurnResult(result)
	if err != nil {
		s.writeInvalidResult(w, billed)
		return
	}
	_, _ = w.Write(append(data, '\n'))
}

// resultKeepsTheContract checks the answer as a whole. Each block was checked
// alone already. The answer must also be one the caller can use and send back:
// call ids that are unique, calls only to tools the turn offered, tool calls if
// and only if the model stopped to use tools, and bounded size.
func resultKeepsTheContract(req TurnRequest, result TurnResult) bool {
	if len(result.Blocks) > maxResultBlocks {
		return false
	}
	tools := make(map[string]bool, len(req.Tools))
	for _, tool := range req.Tools {
		tools[tool.Name] = true
	}
	// An id from an earlier turn would fail the validation of the next request.
	ids := make(map[string]bool)
	for _, message := range req.Messages {
		for _, block := range message.Blocks {
			if block.Kind == BlockToolUse {
				ids[block.ID] = true
			}
		}
	}
	size, calls := 0, 0
	for _, block := range result.Blocks {
		// The signed envelope is a third larger than the state it holds.
		if block.Kind == BlockProviderState && len(block.State) > maxBlockBytes {
			return false
		}
		size += len(block.Text) + len(block.ID) + len(block.Name) + len(block.Arguments) + len(block.State)
		if block.Kind != BlockToolUse {
			continue
		}
		if ids[block.ID] || !tools[block.Name] {
			return false
		}
		ids[block.ID] = true
		calls++
	}
	if size > maxResultBytes {
		return false
	}
	if result.StopReason == StopToolUse {
		return calls > 0
	}
	return calls == 0
}

// safeRequest reports whether the turn holds none of the exact secrets.
func safeRequest(req TurnRequest, secrets []string) bool {
	if containsSecret(req.System, secrets) {
		return false
	}
	for _, tool := range req.Tools {
		if containsSecret(tool.Name, secrets) || containsSecret(tool.Description, secrets) || !safeJSON(tool.Schema, secrets) {
			return false
		}
	}
	for _, message := range req.Messages {
		for _, block := range message.Blocks {
			if !safeBlock(block, secrets) {
				return false
			}
		}
	}
	return true
}

func safeBlock(block Block, secrets []string) bool {
	for _, value := range []string{block.Text, block.ID, block.Name, block.ToolUseID} {
		if containsSecret(value, secrets) {
			return false
		}
	}
	return safeJSON(block.Arguments, secrets) && safeJSON(block.Result, secrets) && safeJSON(block.State, secrets)
}

// Assemble the blocks as JSON objects so provider state keeps its original
// JSON bytes, including whitespace and escape sequences inside the value.
func marshalTurnResult(result TurnResult) ([]byte, error) {
	data, err := json.Marshal(struct {
		TurnResult
		Blocks []Block `json:"blocks,omitempty"`
	}{TurnResult: result})
	if err != nil {
		return nil, err
	}
	data = append(data[:len(data)-1], `,"blocks":[`...)
	for i, block := range result.Blocks {
		if i > 0 {
			data = append(data, ',')
		}
		state := block.State
		block.State = nil
		encoded, err := json.Marshal(block)
		if err != nil {
			return nil, err
		}
		if len(state) == 0 {
			data = append(data, encoded...)
			continue
		}
		data = append(data, encoded[:len(encoded)-1]...)
		data = append(data, `,"state":`...)
		data = append(data, state...)
		data = append(data, '}')
	}
	return append(data, ']', '}'), nil
}

func (s *Server) handleProbe(w http.ResponseWriter, r *http.Request) {
	if s.fixtureProjection != nil {
		s.writeNotConfigured(w)
		return
	}
	provider := s.registry.Provider()
	if provider == nil {
		s.writeNotConfigured(w)
		return
	}
	if !s.readJSON(w, r, &struct{}{}, true) {
		return
	}
	if err := RetryProvider(provider, s.retry).Probe(r.Context()); err != nil {
		s.writeProviderError(w, s.secretsFor(provider), err)
		return
	}
	_ = json.NewEncoder(w).Encode(struct {
		OK bool `json:"ok"`
	}{OK: true})
}

func (s *Server) readJSON(w http.ResponseWriter, r *http.Request, target any, allowEmpty bool) bool {
	if r.ContentLength > MaxRequestBytes {
		s.writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "The request body exceeds 4 MiB.")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxRequestBytes)
	defer r.Body.Close()
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "The request body exceeds 4 MiB.")
			return false
		}
		var readTimeout interface{ Timeout() bool }
		if errors.As(err, &readTimeout) && readTimeout.Timeout() {
			s.writeError(w, http.StatusRequestTimeout, "timeout", "Reading the request took too long.")
			return false
		}
		s.writeError(w, http.StatusBadRequest, "bad_request", "The request body could not be read.")
		return false
	}
	if allowEmpty && len(data) == 0 && r.Header.Get("Content-Type") == "" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		s.writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Use application/json for the request body.")
		return false
	}
	if allowEmpty && len(data) == 0 {
		return true
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if !isJSONObject(data) || decoder.Decode(target) != nil {
		s.writeError(w, http.StatusBadRequest, "bad_request", "The request must contain one valid JSON object with expected fields.")
		return false
	}
	return true
}

func (s *Server) writeInvalidResult(w http.ResponseWriter, usage *Usage) {
	s.writeErrorWith(w, s.secrets, http.StatusBadGateway, errorBody{
		Code: "provider_error", Message: "The provider returned a response the gateway could not use.", Usage: usage,
	})
}

func (s *Server) writeNotConfigured(w http.ResponseWriter) {
	s.writeError(w, http.StatusConflict, "not_configured", "No model provider is configured.")
}

func (s *Server) writeProviderError(w http.ResponseWriter, secrets []string, err error) {
	// Tokens the provider billed for a failed turn are reported where it said.
	var usage *Usage
	if u, ok := UsageOf(err); ok {
		usage = &u
	}
	switch {
	case errors.Is(err, ErrAuth{}):
		s.writeErrorWith(w, secrets, http.StatusBadGateway, errorBody{Code: "auth", Message: "The model provider rejected its credentials.", Usage: usage})
	case errors.Is(err, ErrRateLimited{}):
		// Tell the caller how long to wait, in whole seconds, rounded up. When the
		// provider gave no wait, say one second: try again shortly.
		seconds := int(max(time.Second, retryAfter(err)+time.Second-1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		s.writeErrorWith(w, secrets, http.StatusTooManyRequests, errorBody{
			Code:              "rate_limited",
			Message:           "The model provider is receiving too many requests.",
			RetryAfterSeconds: &seconds,
			Usage:             usage,
		})
	case errors.Is(err, ErrUnavailable{}):
		s.writeErrorWith(w, secrets, http.StatusServiceUnavailable, errorBody{Code: "unavailable", Message: "The model provider is temporarily unavailable.", Usage: usage})
	case errors.Is(err, ErrTimeout{}), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		s.writeErrorWith(w, secrets, http.StatusGatewayTimeout, errorBody{Code: "timeout", Message: "The model provider did not respond in time.", Usage: usage})
	case errors.Is(err, ErrBadRequest{}):
		s.writeErrorWith(w, secrets, http.StatusBadRequest, errorBody{Code: "bad_request", Message: "The model provider rejected the turn request.", Usage: usage})
	case errors.Is(err, ErrRefused{}):
		s.writeErrorWith(w, secrets, http.StatusUnprocessableEntity, errorBody{Code: "refused", Message: "The model provider declined to answer this request.", Usage: usage})
	case errors.Is(err, ErrBadResponse{}):
		s.writeInvalidResult(w, usage)
	default:
		s.writeErrorWith(w, secrets, http.StatusBadGateway, errorBody{Code: "provider_error", Message: "The model provider could not complete the request.", Usage: usage})
	}
}

type errorBody struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	RetryAfterSeconds *int   `json:"retry_after_seconds,omitempty"`
	// Usage is what the provider billed for a turn that failed, when it said.
	Usage *Usage `json:"usage,omitempty"`
}

type errorResponse struct {
	Error errorBody `json:"error"`
}

func (s *Server) writeError(w http.ResponseWriter, status int, code, message string) {
	s.writeErrorWith(w, s.secrets, status, errorBody{Code: code, Message: message})
}

// writeErrorWith redacts the message with the pattern rules and the exact
// secrets: errors are the one place pattern redaction applies.
func (s *Server) writeErrorWith(w http.ResponseWriter, secrets []string, status int, body errorBody) {
	body.Message = Redact(body.Message, secrets...)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorResponse{Error: body})
}

// delayAfterFailedAuth makes a client that sends a wrong key wait a little. It
// ends early when the request ends.
func (s *Server) delayAfterFailedAuth(ctx context.Context) {
	if s.authDelay <= 0 {
		return
	}
	timer := time.NewTimer(s.authDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// requestSecrets are the secrets a request or an answer is refused for. A secret
// shorter than MinExactCheckBytes could appear in ordinary text, so it is not
// checked this way. Redaction of answers and errors still covers it.
func requestSecrets(secrets []string) []string {
	var out []string
	for _, secret := range secrets {
		if len(secret) >= MinExactCheckBytes {
			out = append(out, secret)
		}
	}
	return out
}

// ---- provider state ----

// Provider state is opaque to the caller, and it is hostile input when it comes
// back: it goes to the provider unchanged. The gateway therefore signs what it
// gives out and checks what comes in. The signature covers the run id, the
// provider that made the state, and the state bytes. The state travels as a
// base64 string, so a caller that stores and re-encodes it (a JSON database
// reorders keys and whitespace) does not break the signature.
type stateEnvelope struct {
	Sig  string `json:"sig"`
	Data string `json:"data"`
}

// providerBinding names the provider a state belongs to.
func providerBinding(name, fingerprint string) string {
	if fingerprint != "" {
		return name + "|" + fingerprint
	}
	return name
}

func (s *Server) stateSignature(runID, binding string, data []byte) []byte {
	mac := hmac.New(sha256.New, s.stateKey)
	for _, part := range []string{"state", runID, binding} {
		mac.Write([]byte(strconv.Itoa(len(part)) + ":" + part))
	}
	mac.Write(data)
	return mac.Sum(nil)
}

// sealProviderState wraps the state a provider returned in a signed envelope.
func (s *Server) sealProviderState(runID, binding string, state json.RawMessage) json.RawMessage {
	sealed, _ := json.Marshal(stateEnvelope{
		Sig:  hex.EncodeToString(s.stateSignature(runID, binding, state)),
		Data: base64.StdEncoding.EncodeToString(state),
	})
	return sealed
}

// openProviderState checks every provider state block of a request and puts the
// original state back in its place. It reports false when one is not valid for
// this run and this provider.
func (s *Server) openProviderState(req *TurnRequest, binding string) bool {
	for i := range req.Messages {
		for j := range req.Messages[i].Blocks {
			block := &req.Messages[i].Blocks[j]
			if block.Kind != BlockProviderState {
				continue
			}
			var envelope stateEnvelope
			decoder := json.NewDecoder(bytes.NewReader(block.State))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&envelope) != nil || decoder.More() {
				return false
			}
			signature, err := hex.DecodeString(envelope.Sig)
			if err != nil {
				return false
			}
			data, err := base64.StdEncoding.DecodeString(envelope.Data)
			if err != nil || !hmac.Equal(signature, s.stateSignature(req.RunID, binding, data)) || !json.Valid(data) {
				return false
			}
			block.State = json.RawMessage(data)
		}
	}
	return true
}
