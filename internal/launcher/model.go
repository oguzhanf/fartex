package launcher

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// The model commands (M1d): fartex model set | status | remove | check.
//
// The launcher keeps the model settings in the state directory:
//
//	model/provider.json         the provider file of the gateway: family, address, model id,
//	                            and the path of the credential file inside the container.
//	                            It never holds a credential.
//	secrets/model_credential    the credential, written once, without a line break. It is
//	                            given to the gateway as a secret file and to nothing else.
//	model/qualification.json    the stored result of the last qualification check.
//	model-status/status.json    what the api may show: no secret, no path. The api mounts
//	                            only this folder, read only.
//	model.yaml                  the compose overlay (gateway provider, credential, egress).
//
// The credential is never a command-line argument, never in the environment, never
// printed and never logged. It comes from a file, from standard input (one line),
// or from a prompt that hides what is typed.
const (
	modelDirName        = "model"
	modelStatusDirName  = "model-status"
	providerFileName    = "provider.json"
	qualificationName   = "qualification.json"
	statusFileName      = "status.json"
	credentialSecret    = "model_credential"
	containerCredential = "/run/private/model_credential"

	familyAnthropic = "anthropic"
	familyOpenAI    = "openai_compatible"

	anthropicHost = "api.anthropic.com"

	minCredentialBytes = 8
	maxCredentialBytes = 4096
	maxReasonBytes     = 300
	maxReasons         = 10
)

// modelWait is how long a command waits for the gateway to become healthy after
// it was recreated. It is a variable so tests can shorten it.
var modelWait = 90 * time.Second

const modelUsage = "Usage: fartex model set --family anthropic|openai_compatible --model ID [--base-url URL] [--credential-file FILE | --credential-stdin] [--allow-insecure-http] [--max-tokens-field max_tokens|max_completion_tokens] | fartex model status | fartex model check [--yes] | fartex model remove"

const subscriptionNotice = "Only API credentials work. A consumer or team chat subscription cannot be used."

var modelIDShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,199}$`)

// providerFile is the file that the gateway reads (FARTEX_GATEWAY_PROVIDER_FILE).
// Its fields are the ones of cmd/fartex-gateway; the gateway refuses unknown fields.
type providerFile struct {
	Family            string `json:"family"`
	BaseURL           string `json:"base_url,omitempty"`
	Model             string `json:"model"`
	CredentialFile    string `json:"credential_file"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http,omitempty"`
	MaxTokensField    string `json:"max_tokens_field,omitempty"`
}

type qualificationSummary struct {
	Status       string   `json:"status"`
	Limits       []string `json:"limits,omitempty"`
	Reasons      []string `json:"reasons,omitempty"`
	Inconclusive bool     `json:"inconclusive,omitempty"`
	CheckedAt    string   `json:"checked_at"`
}

// storedQualification is model/qualification.json. ProviderSHA256 is the hash of
// provider.json at the time of the check: the result applies only while the file
// is the same. Fingerprint is the gateway's own fingerprint of the provider.
type storedQualification struct {
	ProviderSHA256 string               `json:"provider_sha256"`
	Fingerprint    string               `json:"fingerprint,omitempty"`
	Result         qualificationSummary `json:"result"`
}

// modelStatusFile is model-status/status.json, read by the api.
type modelStatusFile struct {
	Version       int                   `json:"version"`
	Family        string                `json:"family"`
	Model         string                `json:"model"`
	BaseHost      string                `json:"base_host"`
	Local         bool                  `json:"local"`
	SetAt         string                `json:"set_at"`
	Qualification *qualificationSummary `json:"qualification"`
}

func (l *Launcher) modelUsage() int {
	fmt.Fprintln(l.out, modelUsage)
	return 2
}

func (l *Launcher) modelCommand(ctx context.Context, args []string) int {
	if len(args) == 0 {
		return l.modelUsage()
	}
	switch args[0] {
	case "set", "check":
	case "status", "remove":
		if len(args) != 1 {
			return l.modelUsage()
		}
	default:
		return l.modelUsage()
	}
	home, err := stateHome()
	if err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be located. Set FARTEX_HOME to a valid directory.")
		return 1
	}
	switch args[0] {
	case "set":
		return l.modelSet(ctx, home, args[1:])
	case "status":
		return l.modelStatus(ctx, home)
	case "remove":
		return l.modelRemove(ctx, home)
	default:
		return l.modelCheck(ctx, home, args[1:])
	}
}

// ---- files ----

func modelPath(home string, parts ...string) string {
	return filepath.Join(append([]string{home}, parts...)...)
}

func modelConfigured(home string) bool {
	_, errProvider := os.Stat(modelPath(home, modelDirName, providerFileName))
	_, errCredential := os.Stat(modelPath(home, secretsDirName, credentialSecret))
	return errProvider == nil && errCredential == nil
}

func readProvider(home string) (providerFile, []byte, error) {
	data, err := os.ReadFile(modelPath(home, modelDirName, providerFileName))
	if err != nil {
		return providerFile{}, nil, err
	}
	var provider providerFile
	if err := json.Unmarshal(data, &provider); err != nil {
		return providerFile{}, nil, err
	}
	return provider, data, nil
}

func providerHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// writeFileIn writes a file of a state subfolder through a temporary file and a
// rename, with mode 0644: the files of the model and model-status folders hold no
// secret, and the container user must be able to read them.
func writeFileIn(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Chmod(0o644); err != nil && !errors.Is(err, os.ErrPermission) {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, name))
}

func removeIfPresent(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// loadQualification returns the stored result when it belongs to the provider file
// as it is now. A result of an earlier provider is never shown.
func loadQualification(home string, providerBytes []byte) *storedQualification {
	data, err := os.ReadFile(modelPath(home, modelDirName, qualificationName))
	if err != nil {
		return nil
	}
	var stored storedQualification
	if json.Unmarshal(data, &stored) != nil || stored.ProviderSHA256 == "" || stored.ProviderSHA256 != providerHash(providerBytes) {
		return nil
	}
	return &stored
}

// writeModelStatus makes model-status/status.json from the provider file and the
// stored result, or removes it when no model is configured.
func writeModelStatus(home string, setAt time.Time) error {
	path := modelPath(home, modelStatusDirName, statusFileName)
	if !modelConfigured(home) {
		return removeIfPresent(path)
	}
	provider, raw, err := readProvider(home)
	if err != nil {
		return err
	}
	host, local := providerHost(provider)
	status := modelStatusFile{Version: 1, Family: provider.Family, Model: provider.Model, BaseHost: host, Local: local}
	switch {
	case !setAt.IsZero():
		status.SetAt = setAt.UTC().Format(time.RFC3339)
	default:
		// A later change (a check result) keeps the time the model was set.
		status.SetAt = time.Now().UTC().Format(time.RFC3339)
		if existing, err := os.ReadFile(path); err == nil {
			var old modelStatusFile
			if json.Unmarshal(existing, &old) == nil && old.SetAt != "" {
				status.SetAt = old.SetAt
			}
		}
	}
	if stored := loadQualification(home, raw); stored != nil {
		result := stored.Result
		status.Qualification = &result
	}
	data, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return err
	}
	return writeFileIn(modelPath(home, modelStatusDirName), statusFileName, append(data, '\n'))
}

// providerHost returns the host (with a port, when one is given) that receives case
// data, and whether the provider is on this network.
func providerHost(provider providerFile) (host string, local bool) {
	raw := provider.BaseURL
	if raw == "" {
		return anthropicHost, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw, false
	}
	return u.Host, isLocalHost(u.Hostname())
}

// isLocalHost says whether a provider host is on this machine or on a private
// network. The portal says "stays on this network" for it. A name is local only
// when it is clearly an internal name; an address is local when it is a loopback,
// private, link-local or unique-local address.
func isLocalHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	switch {
	case host == "", host == "localhost", strings.HasSuffix(host, ".localhost"), host == "host.docker.internal":
		return host != ""
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	if !strings.Contains(host, ".") {
		return true // a name with no dot is a name on the local network (a container, a host)
	}
	for _, suffix := range []string{".local", ".lan", ".internal", ".home.arpa", ".localdomain"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func dataNotice(host string, local bool) string {
	if local {
		return "Case data stays on this network (" + host + ")."
	}
	return "Case data is sent to " + host + "."
}

// ---- model set ----

type modelSetOptions struct {
	family, model, baseURL, credentialFile, maxTokensField string
	credentialStdin, allowInsecureHTTP                     bool
}

func parseModelSet(args []string) (modelSetOptions, bool) {
	var o modelSetOptions
	flags := flag.NewFlagSet("model set", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.family, "family", "", "")
	flags.StringVar(&o.model, "model", "", "")
	flags.StringVar(&o.baseURL, "base-url", "", "")
	flags.StringVar(&o.credentialFile, "credential-file", "", "")
	flags.BoolVar(&o.credentialStdin, "credential-stdin", false, "")
	flags.BoolVar(&o.allowInsecureHTTP, "allow-insecure-http", false, "")
	flags.StringVar(&o.maxTokensField, "max-tokens-field", "", "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return o, false
	}
	o.family = strings.ReplaceAll(o.family, "-", "_")
	return o, true
}

// validateBaseURL applies the rules of the gateway (it checks again at start): https,
// or http to this machine, or http with --allow-insecure-http; no user info, query
// or fragment.
func validateBaseURL(raw string, allowInsecure bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := strings.ToLower(u.Hostname())
		if ip := net.ParseIP(host); allowInsecure || host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return true
		}
	}
	return false
}

func hasControl(text string) bool {
	for _, r := range text {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == utf8.RuneError {
			return true
		}
	}
	return false
}

const credentialRules = "The credential must be one line of 8 to 4096 characters, with no control characters."

// cleanCredential trims the line break and checks the shape. It never puts the
// value in a message.
func cleanCredential(raw string) (string, bool) {
	value := strings.TrimSpace(raw)
	if len(value) < minCredentialBytes || len(value) > maxCredentialBytes || hasControl(value) {
		return "", false
	}
	return value, true
}

func readCredentialFile(path string) (string, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxCredentialBytes+16))
	if err != nil || len(data) > maxCredentialBytes+8 {
		return "", false
	}
	return cleanCredential(string(data))
}

func (l *Launcher) modelSet(ctx context.Context, home string, args []string) int {
	opts, ok := parseModelSet(args)
	if !ok {
		return l.modelUsage()
	}
	if opts.credentialStdin && opts.credentialFile != "" {
		fmt.Fprintln(l.out, "Give the credential in one way only: --credential-file or --credential-stdin.")
		return 2
	}
	if opts.family != familyAnthropic && opts.family != familyOpenAI {
		fmt.Fprintln(l.out, "The model family must be anthropic or openai_compatible. Use openai_compatible for any server that speaks the chat completions API, hosted or on your own network.")
		return 2
	}
	if !modelIDShape.MatchString(opts.model) {
		fmt.Fprintln(l.out, "Give the model id with --model. It uses letters, digits and . _ : / @ + - only, and is at most 200 characters.")
		return 2
	}
	switch {
	case opts.baseURL == "" && opts.family == familyOpenAI:
		fmt.Fprintln(l.out, "The openai_compatible family needs --base-url, for example https://models.example.com/v1.")
		return 2
	case opts.baseURL != "" && !validateBaseURL(opts.baseURL, opts.allowInsecureHTTP):
		fmt.Fprintln(l.out, "The base URL is not valid. Use https://host/path with no user name, query or fragment. Plain http works only for this machine, or with --allow-insecure-http for a server on a network you trust.")
		return 2
	}
	switch opts.maxTokensField {
	case "":
	case "max_tokens", "max_completion_tokens":
		if opts.family != familyOpenAI {
			fmt.Fprintln(l.out, "--max-tokens-field applies to the openai_compatible family only.")
			return 2
		}
	default:
		fmt.Fprintln(l.out, "The max tokens field must be max_tokens or max_completion_tokens.")
		return 2
	}

	credential, ok := l.takeCredential(ctx, opts)
	if !ok {
		return 2
	}

	if err := ensureStateHome(home); err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be created. Check write access or set FARTEX_HOME to a writable directory.")
		return 1
	}
	lock, err := lockInstallation(home)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()
	inst, err := loadInstallation(home)
	if err != nil {
		return l.stateError()
	}

	provider := providerFile{Family: opts.family, BaseURL: strings.TrimRight(opts.baseURL, "/"), Model: opts.model,
		CredentialFile: containerCredential, AllowInsecureHTTP: opts.allowInsecureHTTP, MaxTokensField: opts.maxTokensField}
	data, err := json.MarshalIndent(provider, "", "  ")
	if err != nil {
		return l.modelWriteError()
	}
	secretsDir := modelPath(home, secretsDirName)
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return l.modelWriteError()
	}
	_ = os.Chmod(secretsDir, 0o700)
	// The credential first, then the provider file, so a stop in between never leaves
	// a provider file without its credential.
	if err := writeSecretFile(secretsDir, credentialSecret, credential); err != nil {
		return l.modelWriteError()
	}
	if err := removeIfPresent(modelPath(home, modelDirName, qualificationName)); err != nil {
		return l.modelWriteError()
	}
	if err := writeFileIn(modelPath(home, modelDirName), providerFileName, append(data, '\n')); err != nil {
		return l.modelWriteError()
	}
	var installID string
	if inst.state != nil {
		installID = inst.state.InstallID
	}
	if err := writeStateFile(home, modelFile, []byte(modelComposeText(installID)), false); err != nil {
		return l.modelWriteError()
	}
	if err := writeModelStatus(home, time.Now()); err != nil {
		return l.modelWriteError()
	}

	host, local := providerHost(provider)
	fmt.Fprintf(l.out, "The model is set: %s (%s). The credential is stored in the secrets folder of the Fartex state directory and is given only to the gateway.\n", opts.model, opts.family)
	fmt.Fprintln(l.out, dataNotice(host, local))
	fmt.Fprintln(l.out, subscriptionNotice)
	fmt.Fprintln(l.out, "The model has not been checked. Run: fartex model check")
	return l.applyModel(ctx, home, inst, []string{credential})
}

func (l *Launcher) modelWriteError() int {
	fmt.Fprintln(l.out, "The model settings could not be saved. Check that you have write access to the Fartex state directory.")
	return 1
}

// takeCredential reads the credential from the file, from standard input or from
// the hidden prompt. It prints a plain message and returns false when it cannot.
func (l *Launcher) takeCredential(ctx context.Context, opts modelSetOptions) (string, bool) {
	var (
		value string
		ok    bool
	)
	switch {
	case opts.credentialFile != "":
		if value, ok = readCredentialFile(opts.credentialFile); !ok {
			fmt.Fprintln(l.out, "The credential file could not be used. "+credentialRules)
		}
		return value, ok
	case opts.credentialStdin:
		line, err := bufio.NewReaderSize(l.in, maxCredentialBytes+16).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			fmt.Fprintln(l.out, "The credential could not be read from standard input.")
			return "", false
		}
		if value, ok = cleanCredential(line); !ok {
			fmt.Fprintln(l.out, "The credential on standard input could not be used. "+credentialRules)
		}
		return value, ok
	case !l.stdinTTY():
		fmt.Fprintln(l.out, "There is no terminal to ask for the credential. Give it with --credential-file FILE, or with --credential-stdin (one line on standard input). It is never read from an argument.")
		return "", false
	}
	type answer struct {
		value string
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		v, err := l.hiddenPrompt(l.out, "Credential (what you type is hidden): ")
		done <- answer{v, err}
	}()
	select {
	case a := <-done:
		if a.err != nil {
			fmt.Fprintln(l.out, "The credential could not be read from the terminal. Use --credential-file FILE instead.")
			return "", false
		}
		if value, ok = cleanCredential(a.value); !ok {
			fmt.Fprintln(l.out, "The credential could not be used. "+credentialRules)
		}
		return value, ok
	case <-ctx.Done():
		restoreTerminal()
		fmt.Fprintln(l.out)
		fmt.Fprintln(l.out, "Stopped. Nothing was saved.")
		return "", false
	}
}

// applyModel makes a running stack use the model files: it recreates the gateway
// (the overlay changed its settings) and waits for it to be healthy. With no running
// stack, the files are used at the next start.
func (l *Launcher) applyModel(ctx context.Context, home string, inst installation, secrets []string) int {
	if inst.state == nil {
		fmt.Fprintln(l.out, "Fartex is not running here yet. The model is used when Fartex starts: run fartex up")
		return 0
	}
	services, ok := l.services(ctx, home)
	if !ok {
		fmt.Fprintln(l.out, "The model is saved, but Fartex could not read its service status. Check that Docker is running, then run fartex down and fartex up.")
		return 1
	}
	if _, present := services["gateway"]; !present {
		fmt.Fprintln(l.out, "The model is saved. The running Fartex was started before the model gateway existed: run fartex down, then fartex up.")
		return 0
	}
	all := append(inst.secrets(), secrets...)
	startup, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	result := l.compose(startup, home, "up", "-d", "--no-deps", "gateway")
	if !result.ok() {
		l.showComposeError(result.stderr, all)
		fmt.Fprintln(l.out, "The gateway could not be started with the new model settings. To go back to no model, run: fartex model remove")
		return 1
	}
	if !l.waitGatewayHealthy(ctx, home) {
		l.showLogs(context.WithoutCancel(ctx), home, "gateway", all)
		fmt.Fprintln(l.out, "The gateway did not become healthy with these model settings. Check the settings with: fartex model status. To go back to no model, run: fartex model remove")
		return 1
	}
	fmt.Fprintln(l.out, "The gateway is running with the model settings.")
	return 0
}

func (l *Launcher) waitGatewayHealthy(ctx context.Context, home string) bool {
	stopProbes := l.watchPodmanHealth(ctx, home)
	defer stopProbes()
	deadline := time.Now().Add(modelWait)
	for {
		if services, ok := l.services(ctx, home); ok && services["gateway"].healthy() {
			return true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 || ctx.Err() != nil {
			return false
		}
		wait := pollInterval
		if wait > remaining {
			wait = remaining
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
}

// ---- model status ----

func (l *Launcher) modelStatus(ctx context.Context, home string) int {
	if !modelConfigured(home) {
		fmt.Fprintln(l.out, "No model is connected. Fartex works fully without one.")
		fmt.Fprintln(l.out, "To connect one, run: fartex model set --family anthropic --model MODEL")
		fmt.Fprintln(l.out, subscriptionNotice)
		return 0
	}
	provider, raw, err := readProvider(home)
	if err != nil {
		fmt.Fprintln(l.out, "The model settings could not be read. Run fartex model set again, or fartex model remove.")
		return 1
	}
	host, local := providerHost(provider)
	fmt.Fprintf(l.out, "Model: %s (%s)\n", cleanLine(provider.Model, 200), provider.Family)
	fmt.Fprintln(l.out, dataNotice(cleanLine(host, 200), local))
	fmt.Fprintln(l.out, "The credential is stored in the secrets folder of the Fartex state directory and is given only to the gateway.")
	if stored := loadQualification(home, raw); stored != nil {
		fmt.Fprintln(l.out, qualificationSentence(stored.Result)+" Checked at "+cleanLine(stored.Result.CheckedAt, 40)+".")
	} else {
		fmt.Fprintln(l.out, "The model has not been checked. Run: fartex model check")
	}
	if inst, err := loadInstallation(home); err == nil && inst.state != nil {
		if services, ok := l.services(ctx, home); ok {
			fmt.Fprintf(l.out, "The gateway is %s.\n", services["gateway"].description())
		}
	}
	return 0
}

func qualificationSentence(q qualificationSummary) string {
	var b strings.Builder
	switch q.Status {
	case "qualified":
		b.WriteString("The model is qualified.")
	case "qualified_with_limits":
		b.WriteString("The model is qualified with limits.")
		for _, text := range q.Limits {
			b.WriteString(" " + text)
		}
	default:
		b.WriteString("The model is not qualified. It can still be used, and every note it writes carries a warning.")
		for _, text := range q.Reasons {
			b.WriteString(" " + text)
		}
	}
	return b.String()
}

// cleanLine makes text from the gateway or a file fit for one line of output.
func cleanLine(text string, limit int) string {
	var b strings.Builder
	for _, r := range text {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == utf8.RuneError {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > limit {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func cleanList(items []string) []string {
	var out []string
	for _, item := range items {
		if len(out) == maxReasons {
			break
		}
		if text := cleanLine(item, maxReasonBytes); text != "" {
			out = append(out, text)
		}
	}
	return out
}

// ---- model remove ----

func (l *Launcher) modelRemove(ctx context.Context, home string) int {
	if err := ensureStateHome(home); err != nil {
		fmt.Fprintln(l.out, "The Fartex state directory could not be created. Check write access or set FARTEX_HOME to a writable directory.")
		return 1
	}
	lock, err := lockInstallation(home)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()
	inst, err := loadInstallation(home)
	if err != nil {
		return l.stateError()
	}
	had := modelConfigured(home)
	for _, path := range []string{
		modelPath(home, modelStatusDirName, statusFileName),
		modelPath(home, modelDirName, qualificationName),
		modelPath(home, modelDirName, providerFileName),
		modelPath(home, secretsDirName, credentialSecret),
		modelPath(home, modelFile),
	} {
		if err := removeIfPresent(path); err != nil {
			fmt.Fprintln(l.out, "The model settings could not be removed. Check that you have write access to the Fartex state directory.")
			return 1
		}
	}
	if !had {
		fmt.Fprintln(l.out, "No model was connected. Nothing changed.")
		return 0
	}
	fmt.Fprintln(l.out, "The model and its credential were removed from the state directory. Fartex works without a model.")
	code := l.applyModel(ctx, home, inst, nil)
	if inst.state != nil {
		// The network with a route out belonged to the overlay. Remove it, as far as it is
		// this project's and nothing uses it any more. A failure is not an error.
		if exists, err := l.checkResource(ctx, "network", "fartex_egress"); exists && err == nil {
			l.containerCommand(ctx, "network", "rm", "fartex_egress")
		}
	}
	return code
}

// ---- model check ----

func (l *Launcher) modelCheck(ctx context.Context, home string, args []string) int {
	flags := flag.NewFlagSet("model check", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	yes := flags.Bool("yes", false, "")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return l.modelUsage()
	}
	if !modelConfigured(home) {
		fmt.Fprintln(l.out, "No model is connected, so there is nothing to check. To connect one, run: fartex model set")
		return 1
	}
	inst, err := loadInstallation(home)
	if err != nil {
		return l.stateError()
	}
	if inst.state == nil {
		fmt.Fprintln(l.out, "Fartex is not running here yet. Run: fartex up")
		return 1
	}
	services, ok := l.services(ctx, home)
	if !ok {
		return l.statusError()
	}
	if !services["gateway"].healthy() {
		fmt.Fprintln(l.out, "The gateway is not running. Run: fartex up")
		return 1
	}
	secrets := inst.secrets()
	if data, err := os.ReadFile(modelPath(home, secretsDirName, credentialSecret)); err == nil {
		secrets = append(secrets, strings.TrimSpace(string(data)))
	}

	spend := l.compose(ctx, home, "exec", "-T", "gateway", "/app/fartex-gateway", "qualify", "spend")
	statement := cleanLine(strings.TrimSpace(redact(spend.stdout, secrets...)), 600)
	if !spend.ok() || statement == "" {
		fmt.Fprintln(l.out, "The expected spend of the check could not be read from the gateway, so the check did not run. Nothing was spent.")
		return 1
	}
	fmt.Fprintln(l.out, statement)
	if !*yes {
		fmt.Fprint(l.out, "This calls your provider and uses money. Type yes to run the check: ")
		line, _ := bufio.NewReader(l.in).ReadString('\n')
		fmt.Fprintln(l.out)
		if answer := strings.ToLower(strings.TrimSpace(line)); answer != "y" && answer != "yes" {
			fmt.Fprintln(l.out, "The check did not run. Nothing was spent.")
			return 1
		}
	}

	run, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	result := l.compose(run, home, "exec", "-T", "gateway", "/app/fartex-gateway", "qualify")
	var report struct {
		Status       string   `json:"status"`
		Limits       []string `json:"limits"`
		Reasons      []string `json:"reasons"`
		Inconclusive bool     `json:"inconclusive"`
		Fingerprint  string   `json:"fingerprint"`
		RanAt        string   `json:"ran_at"`
	}
	if result.exitCode == 1 || result.exitCode < 0 || json.Unmarshal([]byte(strings.TrimSpace(result.stdout)), &report) != nil ||
		(report.Status != "qualified" && report.Status != "qualified_with_limits" && report.Status != "not_qualified") {
		fmt.Fprintln(l.out, "The check could not run to the end. The gateway or the provider did not answer as expected. Check the settings with: fartex model status")
		return 1
	}
	summary := qualificationSummary{Status: report.Status, Limits: cleanList(report.Limits), Reasons: cleanList(report.Reasons),
		Inconclusive: report.Inconclusive, CheckedAt: cleanLine(report.RanAt, 40)}
	if summary.CheckedAt == "" {
		summary.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if report.Inconclusive {
		fmt.Fprintln(l.out, "The model could not be judged: the provider could not be reached, rejected the credential or limited the requests.")
		for _, text := range summary.Reasons {
			fmt.Fprintln(l.out, text)
		}
		fmt.Fprintln(l.out, "No result was stored. Check the settings and the credential, then run the check again.")
		return 1
	}

	lock, err := lockInstallation(home)
	if err != nil {
		return l.lockError()
	}
	defer lock.Close()
	_, raw, err := readProvider(home)
	if err != nil {
		return l.modelWriteError()
	}
	stored := storedQualification{ProviderSHA256: providerHash(raw), Fingerprint: cleanLine(report.Fingerprint, 200), Result: summary}
	data, _ := json.MarshalIndent(stored, "", "  ")
	if err := writeFileIn(modelPath(home, modelDirName), qualificationName, append(data, '\n')); err != nil {
		return l.modelWriteError()
	}
	if err := writeModelStatus(home, time.Time{}); err != nil {
		return l.modelWriteError()
	}
	fmt.Fprintln(l.out, qualificationSentence(summary))
	return 0
}
