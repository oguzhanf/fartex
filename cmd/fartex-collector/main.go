// Command fartex-collector is the collection service. It takes collection jobs
// from the ledger and stores what the endpoints send as evidence.
//
// "fartex-collector bootstrap" is the one-shot step that prepares Velociraptor
// (server configuration, client configuration, API identities). It runs in its
// own container, collector-init, which is the only fartex service that can write
// the Velociraptor volumes. The long-running service does not.
package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	assets "github.com/oguzhanf/fartex/deploy/collector"
	"github.com/oguzhanf/fartex/internal/collector"
	"github.com/oguzhanf/fartex/internal/collector/vr"
	"github.com/oguzhanf/fartex/internal/detect/evtx"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/procsec"
)

const (
	healthFile     = "/tmp/fartex-collector.alive"
	healthInterval = 5 * time.Second
	// healthMaxAge is how old the health file may be. The file only proves that
	// the collector itself runs; it does not depend on Velociraptor answering.
	healthMaxAge = 30 * time.Second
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
	var err error
	if len(os.Args) > 1 && os.Args[1] == "bootstrap" {
		err = bootstrap(ctx)
	} else {
		err = run(ctx)
	}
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

// bootstrap prepares Velociraptor and exits. It must finish before the server
// starts, because the server reads its users when it starts; the compose file
// makes the server and the collector wait for this step to end with success.
func bootstrap(ctx context.Context) error {
	setup := collector.Bootstrap{
		ConfigDir: envOrDefault("FARTEX_VR_CONFIG_DIR", "/vr-config"),
		KeyDir:    envOrDefault("FARTEX_VR_KEY_DIR", "/vr-keys"),
		ClientDir: envOrDefault("FARTEX_VR_CLIENT_DIR", "/vr-client"),
		ServerURL: envOrDefault("FARTEX_ENDPOINT_URL", "https://velociraptor:8000/"),
		Runner:    vr.ExecRunner{Binary: envOrDefault("FARTEX_VELOCIRAPTOR_BIN", "/usr/local/bin/velociraptor")},
		Assets:    assets.Files,
		Log:       log.Printf,
	}
	if err := setup.Run(ctx); err != nil {
		log.Printf("bootstrap: %v", err)
		return errors.New("The collection service could not prepare Velociraptor. Check the collector-init log and the volumes fartex-vr-config, fartex-vr-client and fartex-collector-keys.")
	}
	log.Printf("Velociraptor is prepared.")
	return nil
}

func run(ctx context.Context) error {
	databaseURL := os.Getenv("FARTEX_DB_URL")
	if databaseURL == "" {
		return errors.New("The database connection is missing. Start Fartex with the launcher to set FARTEX_DB_URL.")
	}
	// The password is read once from its secret file, then the process is made
	// non-dumpable, before Velociraptor or any other child can start.
	password, err := procsec.LoadSecret(os.Getenv("FARTEX_DB_PASSWORD_FILE"))
	if err != nil {
		return errors.New("The database password file could not be read. Restart Fartex with the launcher.")
	}
	binary := envOrDefault("FARTEX_VELOCIRAPTOR_BIN", "/usr/local/bin/velociraptor")
	keyDir := envOrDefault("FARTEX_VR_KEY_DIR", "/vr-keys")
	runner := vr.ExecRunner{Binary: binary}

	profiles, err := collector.LoadProfiles(assets.Files)
	if err != nil {
		return errors.New("The built-in collection profiles are not valid. Rebuild the fartex-collector image.")
	}
	store, err := evidence.OpenStore(envOrDefault("FARTEX_EVIDENCE_DIR", "/data/evidence"), evidence.OwnerCollector)
	if err != nil {
		return errors.New("The collection service could not open the evidence directory. Check that the evidence volume is mounted and writable.")
	}
	defer store.Close()
	database, err := ledger.OpenWithPassword(ctx, databaseURL, password)
	if err != nil {
		return errors.New("The database connection settings are invalid. Restart Fartex with the launcher.")
	}
	defer database.Close()
	database.SetBlobCheck(func(_ context.Context, hash string) (bool, error) { return store.HasBlob(hash), nil })
	database.SetEvtxCheck(evtx.StoreCheck(store))
	required, err := ledger.LatestSchemaVersion()
	if err != nil {
		return errors.New("The built-in ledger schema is not valid. Rebuild the fartex-collector image.")
	}
	if err := waitForSchema(ctx, database, required); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	if version, err := collector.VersionOf(ctx, runner); err != nil {
		log.Printf("The version of Velociraptor could not be read: %v", err)
	} else if err := database.SetMeta(ctx, "velociraptor.version", version); err != nil {
		log.Printf("The version of Velociraptor could not be saved: %v", err)
	}

	hostname, _ := os.Hostname()
	worker := &collector.Worker{
		DB:       database,
		Store:    store,
		VR:       &vr.Client{Runner: runner, KeyDir: keyDir},
		Profiles: profiles,
		Name:     "collector-" + hostname,
		Log:      log.Printf,
	}
	if d := testDeadline(); d > 0 {
		log.Printf("TEST MODE: the overall deadline of a collection is shortened to %s per part.", d)
		worker.WaitAllowance, worker.DeadlineGrace, worker.TimeoutCap = d, d, d
	}
	go keepAlive(ctx, worker)
	log.Printf("The collection service is running.")
	return worker.Run(ctx)
}

// waitForSchema waits until the ledger-init step has applied the migrations of
// this version, which include the grants of the collector role. The collector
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
			return errors.New("The ledger did not reach the schema that the collection service needs within 5 minutes. Check that the ledger-init step finished.")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// keepAlive touches the health file while the worker loop is alive.
func keepAlive(ctx context.Context, worker *collector.Worker) {
	path := envOrDefault("FARTEX_HEALTH_FILE", healthFile)
	for {
		if time.Since(worker.LastBeat()) < healthMaxAge {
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
