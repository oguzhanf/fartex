package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/procsec"
)

func main() {
	cfg, err := configFromEnv(os.Getenv)
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) >= 2 && os.Args[1] == "qualify" {
		os.Exit(runQualify(ctx, cfg, os.Args[1:], os.Stdout))
	}
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		if !healthy(cfg.addr, cfg.keyFile) {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 1 {
		log.Print("Usage: fartex-gateway [healthcheck | qualify [spend]]")
		os.Exit(1)
	}
	if err := installPrivateSecrets(os.Getenv); err != nil {
		log.Print(err)
		os.Exit(1)
	}
	if err := serve(ctx, cfg); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

// secretCopies are the secret files that the gateway copies into its private
// directory at start: the environment variable that names the mounted source, and
// the one that names the copy that the gateway opens.
var secretCopies = [...]struct{ source, target, subject string }{
	{"FARTEX_GATEWAY_KEY_SOURCE", "FARTEX_GATEWAY_KEY_FILE", "gateway key"},
	{"FARTEX_GATEWAY_CREDENTIAL_SOURCE", "FARTEX_GATEWAY_CREDENTIAL_FILE", "provider credential"},
}

// installPrivateSecrets copies each mounted secret file that has a source into the
// private directory, as a file that only its owner can read. Compose bind-mounts a
// file secret and, outside swarm, ignores the mode that the compose file names, so
// the mounted file is readable by everyone in the container and the gateway would
// refuse it. A variable with no source is skipped: a gateway that is started by
// hand, with its files in place, does not need the copy. The error names no path.
func installPrivateSecrets(getenv func(string) string) error {
	for _, c := range secretCopies {
		source := getenv(c.source)
		if source == "" {
			continue
		}
		target := getenv(c.target)
		if target == "" {
			return errors.New("The gateway has a " + c.subject + " source but no place to copy it. Restart Fartex with the launcher.")
		}
		if err := procsec.InstallPrivateCopy(source, target); err != nil {
			return errors.New("The gateway could not prepare its " + c.subject + " file. Check the secrets of the Fartex state directory and restart Fartex.")
		}
	}
	return nil
}

func serve(ctx context.Context, cfg config) error {
	listener, err := net.Listen("tcp", cfg.addr)
	if err != nil {
		return errors.New("The gateway could not listen on its address.")
	}
	return run(ctx, listener, cfg)
}

// run serves on the listener until ctx ends, then lets requests in progress
// finish. It closes the listener on every path.
func run(ctx context.Context, listener net.Listener, cfg config) error {
	defer listener.Close()
	if cfg.maxTimeout <= 0 {
		cfg.maxTimeout = gateway.DefaultMaxTimeout
	}
	registry := gateway.NewRegistry(nil)
	provider, err := loadProvider(cfg)
	if err != nil {
		return err
	}
	if provider != nil {
		registry.Set(provider)
	}
	announceShortSecrets(provider)
	handler, err := gateway.NewServer(registry, cfg.keyFile, gateway.ServerOptions{MaxTimeout: cfg.maxTimeout})
	if err != nil {
		return err
	}
	server := newHTTPServer(handler, cfg.maxTimeout)

	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			return errors.New("The gateway HTTP server stopped unexpectedly.")
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), shutdownGrace(cfg.maxTimeout))
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return errors.New("The gateway could not finish shutting down in time.")
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			return errors.New("The gateway HTTP server stopped unexpectedly.")
		}
	}
	return nil
}

// announceShortSecrets says, once at start, that the gateway cannot check
// requests for a provider credential shorter than gateway.MinExactCheckBytes: a
// short value could appear in ordinary evidence and block it. The credential is
// still removed from answers and errors. The log line never holds the credential.
func announceShortSecrets(provider gateway.Provider) {
	if provider == nil {
		return
	}
	for _, secret := range gateway.ProviderSecrets(provider) {
		if len(secret) < gateway.MinExactCheckBytes {
			log.Printf("The provider credential is shorter than %d bytes. The gateway does not refuse requests that hold it, because it could match ordinary text. It still removes it from answers and errors. Use a longer credential if the provider allows it.", gateway.MinExactCheckBytes)
			return
		}
	}
}

// shutdownGrace lets a request that holds the longest allowed deadline finish.
func shutdownGrace(maxTimeout time.Duration) time.Duration { return maxTimeout + 5*time.Second }

func newHTTPServer(handler http.Handler, maxTimeout time.Duration) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		// One turn may take minutes, so the write deadline follows the ceiling.
		WriteTimeout:   maxTimeout + 5*time.Second,
		IdleTimeout:    30 * time.Second,
		MaxHeaderBytes: 16 << 10,
		ErrorLog:       log.New(io.Discard, "", 0),
	}
}

// healthy asks the running gateway for its status. The probe goes to the
// address the gateway listens on, or to loopback when it listens on all
// addresses.
func healthy(addr, keyFile string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			host = "::1"
		}
	}
	key, err := gateway.ReadKeyFile(keyFile)
	if err != nil {
		return false
	}
	request, err := http.NewRequest(http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/v1/status", nil)
	if err != nil {
		return false
	}
	request.Header.Set(gateway.GatewayKeyHeader, key)
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	return response.StatusCode == http.StatusOK
}
