// Command fartex-agents is the investigator service. It takes investigation jobs
// from the ledger queue and runs the read-only lead investigator of each one: the
// investigator asks the model gateway for a turn, runs its tool calls against the
// ledger as the least-privilege role fartex_agents, and writes every step and
// every cited note to the ledger.
//
// The service reaches the model only through the gateway (FARTEX_GATEWAY_URL, with
// the key in FARTEX_GATEWAY_KEY_FILE). It holds no model credential. It does not
// migrate the ledger. "fartex-agents healthcheck" is the container health check.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/oguzhanf/fartex/internal/agents"
	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/procsec"
)

const (
	healthFile     = "/tmp/fartex-agents.alive"
	healthInterval = 5 * time.Second
	// healthMaxAge is how old the health file may be. The file is written by a
	// separate loop, so a long investigation does not make it stale.
	healthMaxAge = 60 * time.Second
)

func main() {
	log.SetFlags(0)
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		if err := healthcheck(); err != nil {
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx)
	stop()
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func healthcheck() error {
	info, err := os.Stat(envOrDefault("FARTEX_HEALTH_FILE", healthFile))
	if err != nil {
		return err
	}
	if time.Since(info.ModTime()) > healthMaxAge {
		return errors.New("stale")
	}
	return nil
}

// gatewayURL checks the address of the gateway. It must be an http or https
// address of a host, with no credentials, query or fragment in it.
func gatewayURL(raw string) (string, error) {
	bad := errors.New("FARTEX_GATEWAY_URL must be the address of the model gateway, for example http://fartex-gateway:7790.")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", bad
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func effortFromEnv() (gateway.Effort, error) {
	switch value := os.Getenv("FARTEX_AGENTS_EFFORT"); value {
	case "":
		return gateway.EffortMedium, nil
	case "low", "medium", "high":
		return gateway.Effort(value), nil
	default:
		return "", errors.New("FARTEX_AGENTS_EFFORT must be low, medium or high.")
	}
}

func run(ctx context.Context) error {
	databaseURL := os.Getenv("FARTEX_DB_URL")
	if databaseURL == "" {
		return errors.New("The database connection is missing. Start Fartex with the launcher to set FARTEX_DB_URL.")
	}
	if err := installGatewayKey(); err != nil {
		return err
	}
	address, err := gatewayURL(os.Getenv("FARTEX_GATEWAY_URL"))
	if err != nil {
		return err
	}
	effort, err := effortFromEnv()
	if err != nil {
		return err
	}
	key, err := gateway.ReadKeyFile(os.Getenv("FARTEX_GATEWAY_KEY_FILE"))
	if err != nil {
		return errors.New("The gateway key file could not be read. Restart Fartex with the launcher.")
	}
	// The password is read once from its secret file, then the process is made
	// non-dumpable.
	password, err := procsec.LoadSecret(os.Getenv("FARTEX_DB_PASSWORD_FILE"))
	if err != nil {
		return errors.New("The database password file could not be read. Restart Fartex with the launcher.")
	}
	database, err := ledger.OpenWithPassword(ctx, databaseURL, password)
	if err != nil {
		return errors.New("The database connection settings are invalid. Restart Fartex with the launcher.")
	}
	defer database.Close()
	required, err := ledger.LatestSchemaVersion()
	if err != nil {
		return errors.New("The built-in ledger schema is not valid. Rebuild the fartex-agents image.")
	}
	if err := waitForSchema(ctx, database, required); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}

	hostname, _ := os.Hostname()
	client := agents.NewGatewayClient(address, key)
	// Only the legacy queue is deployed. No flag, job payload or provider
	// configuration can opt this service into provisional fixture trees.
	worker := &agents.Worker{
		Jobs: database,
		Runner: &agents.Runner{
			Store:   database,
			Gateway: client,
			Effort:  effort,
			Log:     log.Printf,
		},
		Name: "agents-" + hostname,
		Log:  log.Printf,
	}
	go keepAlive(ctx, worker)
	// The api cannot reach the gateway, by design. This service can, so it probes the gateway and
	// writes the answer to the ledger, where the api reads it (GET /api/v1/model, field gateway).
	go agents.MonitorGateway(ctx, client, database, ledger.GatewayProbeInterval, log.Printf)
	log.Printf("The investigator service is running (gateway %s).", address)
	return worker.Run(ctx)
}

// installGatewayKey copies the mounted gateway key into the private directory of
// this container as a file that only its owner can read. Compose bind-mounts a
// file secret and ignores the mode that the compose file names (outside swarm), so
// the mounted file is readable by everyone and the key check would refuse it. With
// no FARTEX_GATEWAY_KEY_SOURCE the file named by FARTEX_GATEWAY_KEY_FILE is used as it is.
func installGatewayKey() error {
	source := os.Getenv("FARTEX_GATEWAY_KEY_SOURCE")
	if source == "" {
		return nil
	}
	target := os.Getenv("FARTEX_GATEWAY_KEY_FILE")
	if target == "" {
		return errors.New("The gateway key has a source but no place to copy it. Restart Fartex with the launcher.")
	}
	if err := procsec.InstallPrivateCopy(source, target); err != nil {
		return errors.New("The gateway key file could not be prepared. Restart Fartex with the launcher.")
	}
	return nil
}

// waitForSchema waits until the ledger-init step has applied the migrations of
// this version, which include the grants of the investigator role. The service
// never migrates the ledger itself: its role cannot.
func waitForSchema(ctx context.Context, database *ledger.DB, required int) error {
	deadline := time.Now().Add(5 * time.Minute)
	for {
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		version, err := database.SchemaVersion(attempt)
		cancel()
		if err == nil && version >= required {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("The ledger did not reach the schema that the investigator service needs within 5 minutes. Check that the ledger-init step finished.")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// keepAlive touches the health file while the process runs and the worker loop
// has looked at the queue lately. While an investigation runs, the worker cannot
// beat, so a busy worker counts as alive.
func keepAlive(ctx context.Context, worker *agents.Worker) {
	path := envOrDefault("FARTEX_HEALTH_FILE", healthFile)
	started := time.Now()
	for {
		if time.Since(worker.LastBeat()) < healthMaxAge || time.Since(started) < healthMaxAge || worker.Busy() {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
				now := time.Now()
				if err := os.WriteFile(path, []byte("ok\n"), 0o600); err == nil {
					_ = os.Chtimes(path, now, now)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(healthInterval):
		}
	}
}
