package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/anthropic"
	"github.com/oguzhanf/fartex/internal/gateway/openaicompat"
	"github.com/oguzhanf/fartex/internal/gateway/qualify"
)

// This file is the one place that knows the provider families by name. The
// provider config file holds the family, the address, the model id, and the path
// of the credential file. It never holds a credential.

const maxProviderFileBytes = 64 << 10

// loadFake loads a fake provider script. It is nil in the production binary: the
// fake provider is built in only with the fartex_fake tag (see fake_dev.go), for
// tests, the exit check, and development. A fake that answers instead of a
// model must not be selectable by an environment variable of a running gateway.
var loadFake func(path string) (gateway.Provider, error)

// Keep this legacy file format closed. Neither a fixture policy nor a
// credential source can be selected here. DisallowUnknownFields rejects
// those settings before loading any file credential.
type providerConfig struct {
	Family            string `json:"family"`
	BaseURL           string `json:"base_url"`
	Model             string `json:"model"`
	CredentialFile    string `json:"credential_file"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http"`
	MaxTokensField    string `json:"max_tokens_field"`
}

// defaultAddr is where the gateway listens when nothing says otherwise: this
// machine only. A container that must be reached by another container sets
// FARTEX_GATEWAY_ADDR to a wider address on purpose.
const defaultAddr = "127.0.0.1:7790"

type config struct {
	addr         string
	keyFile      string
	scriptFile   string
	providerFile string
	maxTimeout   time.Duration
}

func configFromEnv(getenv func(string) string) (config, error) {
	cfg := config{
		addr:         getenv("FARTEX_GATEWAY_ADDR"),
		keyFile:      getenv("FARTEX_GATEWAY_KEY_FILE"),
		scriptFile:   getenv("FARTEX_GATEWAY_FAKE_SCRIPT"),
		providerFile: getenv("FARTEX_GATEWAY_PROVIDER_FILE"),
		maxTimeout:   gateway.DefaultMaxTimeout,
	}
	if cfg.addr == "" {
		cfg.addr = defaultAddr
	}
	if value := getenv("FARTEX_GATEWAY_MAX_TIMEOUT_SECONDS"); value != "" {
		seconds, err := strconv.ParseUint(value, 10, 32)
		if err != nil || seconds == 0 {
			return config{}, errors.New("FARTEX_GATEWAY_MAX_TIMEOUT_SECONDS must be a whole number of seconds, 1 or more.")
		}
		cfg.maxTimeout = time.Duration(seconds) * time.Second
	}
	return cfg, nil
}

// loadProvider builds the provider named by the configuration. It returns nil,
// with no error, when nothing is configured: the gateway then idles.
func loadProvider(cfg config) (gateway.Provider, error) {
	switch {
	case cfg.scriptFile != "" && cfg.providerFile != "":
		return nil, errors.New("Set either a fake script or a provider file, not both.")
	case cfg.scriptFile != "":
		if loadFake == nil {
			return nil, errors.New("A fake script is set, but this build of the gateway has no fake provider.")
		}
		provider, err := loadFake(cfg.scriptFile)
		if err != nil {
			return nil, errors.New("The gateway could not load its script. Check FARTEX_GATEWAY_FAKE_SCRIPT.")
		}
		return provider, nil
	case cfg.providerFile == "":
		return nil, nil
	}

	bad := errors.New("The gateway could not load its provider file. Check FARTEX_GATEWAY_PROVIDER_FILE.")
	file, err := os.Open(cfg.providerFile)
	if err != nil {
		return nil, bad
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxProviderFileBytes+1))
	if err != nil || len(data) > maxProviderFileBytes {
		return nil, bad
	}
	var pc providerConfig
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&pc); err != nil {
		return nil, bad
	}
	var extra json.RawMessage
	if decoder.Decode(&extra) != io.EOF {
		return nil, bad
	}

	switch pc.Family {
	case anthropic.Family:
		provider, err := anthropic.New(anthropic.Config{
			CredentialFile: pc.CredentialFile, BaseURL: pc.BaseURL, Model: pc.Model, AllowInsecureHTTP: pc.AllowInsecureHTTP,
		})
		if err != nil {
			return nil, fmt.Errorf("The %s provider is not configured correctly: %w", pc.Family, err)
		}
		return provider, nil
	case openaicompat.Family:
		// Only tests construct the synthetic Chat Completions profile.
		// The deployment file retains the legacy adapter contract.
		provider, err := openaicompat.New(openaicompat.Config{
			Fixture:        nil,
			CredentialFile: pc.CredentialFile, BaseURL: pc.BaseURL, Model: pc.Model,
			AllowInsecureHTTP: pc.AllowInsecureHTTP, MaxTokensField: pc.MaxTokensField,
		})
		if err != nil {
			return nil, fmt.Errorf("The %s provider is not configured correctly: %w", pc.Family, err)
		}
		return provider, nil
	}
	return nil, errors.New("The provider family must be anthropic or openai_compatible.")
}

// runQualify handles "fartex-gateway qualify" and "fartex-gateway qualify
// spend". It writes JSON (or the spend sentence) to out and returns the exit
// code: 0 for qualified or qualified with limits, 2 for not qualified, 3 when
// the provider could not be judged, and 1 for a configuration or run error.
func runQualify(ctx context.Context, cfg config, args []string, out io.Writer) int {
	if len(args) == 2 && args[1] == "spend" {
		fmt.Fprintln(out, qualify.ExpectedSpend(qualify.Options{}).Statement())
		return 0
	}
	if len(args) != 1 {
		return 1
	}
	provider, err := loadProvider(cfg)
	if err != nil || provider == nil {
		return 1
	}
	// No retries: ExpectedSpend counts the turns of the suite, and a retry would
	// be one more. A failure that a retry would cure gives an inconclusive report.
	report, err := qualify.Run(ctx, provider, qualify.Options{})
	if err != nil {
		return 1
	}
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return 1
	}
	// The report holds no secret by construction. Redact the exact secrets once
	// more before it leaves the process.
	fmt.Fprintln(out, gateway.RedactExact(string(encoded), gateway.ProviderSecrets(provider)...))
	switch {
	case report.Inconclusive:
		return 3
	case report.Status == qualify.NotQualified:
		return 2
	}
	return 0
}
