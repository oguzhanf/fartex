// Command fartex-detect is the detection service. It takes detect jobs from the
// ledger, copies each event log from the evidence store (mounted read only) to a
// private scratch folder, runs Chainsaw on the copy, and writes the findings,
// entities and edges to the ledger.
//
// "fartex-detect selfcheck" is the test of the image: it runs `chainsaw
// --version` and checks that the licences, the source offer and the rules are
// there. "fartex-detect healthcheck" is the container health check.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	assets "github.com/oguzhanf/fartex/deploy/detect"
	"github.com/oguzhanf/fartex/internal/detect"
	"github.com/oguzhanf/fartex/internal/detect/chainsaw"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/procsec"
)

const (
	healthFile     = "/tmp/fartex-detect.alive"
	healthInterval = 5 * time.Second
	// healthMaxAge is how old the health file may be. The worker looks at the
	// queue every second, so a stale file means the worker loop stopped. A long
	// analysis does not make it stale: the file is written by a separate loop
	// that only checks that the process runs.
	healthMaxAge = 60 * time.Second
)

func main() {
	log.SetFlags(0)
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "healthcheck":
			if err := healthcheck(); err != nil {
				os.Exit(1)
			}
			return
		case "selfcheck":
			if err := selfcheck(); err != nil {
				log.Print(err)
				os.Exit(1)
			}
			return
		}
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

type selfcheckPaths struct {
	Licences []string
	Offer    string
	Rules    string
}

func defaultSelfcheckPaths() selfcheckPaths {
	return selfcheckPaths{
		Licences: []string{"/licenses/chainsaw/LICENCE", "/licenses/sigma/SIGMA-LICENSE", "/licenses/sigma/LICENSE.Detection.Rules.md"},
		Offer:    "/app/SOURCE-OFFER.txt",
		Rules:    envOrDefault("FARTEX_SIGMA_RULES", "/app/rules/windows"),
	}
}

// checkImageFiles checks that the files that the licences require are in the image.
func checkImageFiles(p selfcheckPaths) error {
	for _, path := range append(append([]string{}, p.Licences...), p.Offer) {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("the image is missing %s", path)
		}
		if info.Size() == 0 {
			return fmt.Errorf("the image has an empty %s", path)
		}
	}
	rules := 0
	_ = filepath.WalkDir(p.Rules, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(path) == ".yml" {
			rules++
		}
		return nil
	})
	if rules == 0 {
		return fmt.Errorf("the image has no rules in %s", p.Rules)
	}
	return nil
}

func newEngine() *chainsaw.Engine {
	return &chainsaw.Engine{
		Binary:      envOrDefault("FARTEX_CHAINSAW_BIN", "/app/chainsaw/chainsaw"),
		RulesDir:    envOrDefault("FARTEX_SIGMA_RULES", "/app/rules/windows"),
		MappingFile: envOrDefault("FARTEX_CHAINSAW_MAPPING", "/app/chainsaw/mappings/sigma-event-logs-all.yml"),
	}
}

// selfcheck is the test of the image. It runs the real Chainsaw.
func selfcheck() error {
	manifest, err := assets.Load()
	if err != nil {
		return err
	}
	version, err := newEngine().Version(context.Background())
	if err != nil {
		return fmt.Errorf("chainsaw does not run: %w", err)
	}
	if version != manifest.Engine.Version {
		return fmt.Errorf("chainsaw reports %s, the image is built for %s", version, manifest.Engine.Version)
	}
	if err := checkImageFiles(defaultSelfcheckPaths()); err != nil {
		return err
	}
	fmt.Printf("chainsaw %s, ruleset %s: licences, source offer and rules are in the image\n", version, manifest.Ruleset.Version)
	return nil
}

func run(ctx context.Context) error {
	databaseURL := os.Getenv("FARTEX_DB_URL")
	if databaseURL == "" {
		return errors.New("The database connection is missing. Start Fartex with the launcher to set FARTEX_DB_URL.")
	}
	// The password is read once from its secret file, then the process is made
	// non-dumpable, before Chainsaw or any other child can start.
	password, err := procsec.LoadSecret(os.Getenv("FARTEX_DB_PASSWORD_FILE"))
	if err != nil {
		return errors.New("The database password file could not be read. Restart Fartex with the launcher.")
	}
	manifest, err := assets.Load()
	if err != nil {
		return errors.New("The built-in ruleset description is not valid. Rebuild the fartex-detect image.")
	}
	store, err := evidence.OpenReadOnly(envOrDefault("FARTEX_EVIDENCE_DIR", "/data/evidence"))
	if err != nil {
		return errors.New("The detection service could not open the evidence directory. Check that the evidence volume is mounted.")
	}
	defer store.Close()
	scratch := envOrDefault("FARTEX_SCRATCH_DIR", "/scratch")
	if info, err := os.Stat(scratch); err != nil || !info.IsDir() {
		return errors.New("The detection service has no scratch directory. Check the scratch mount of the detect service.")
	}
	database, err := ledger.OpenWithPassword(ctx, databaseURL, password)
	if err != nil {
		return errors.New("The database connection settings are invalid. Restart Fartex with the launcher.")
	}
	defer database.Close()
	required, err := ledger.LatestSchemaVersion()
	if err != nil {
		return errors.New("The built-in ledger schema is not valid. Rebuild the fartex-detect image.")
	}
	if err := waitForSchema(ctx, database, required); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}

	hostname, _ := os.Hostname()
	worker := &detect.Worker{
		DB:             database,
		Store:          store,
		Engine:         newEngine(),
		ScratchDir:     scratch,
		RulesetVersion: manifest.Ruleset.Version,
		Name:           "detect-" + hostname,
		Log:            log.Printf,
	}
	if size, pause := testBatch(); size > 0 || pause > 0 {
		log.Printf("TEST MODE: batch size %d, pause %s after each batch.", size, pause)
		worker.BatchSize, worker.BatchPause = size, pause
	}
	go keepAlive(ctx, worker)
	log.Printf("The detection service is running (chainsaw %s, ruleset %s).", manifest.Engine.Version, manifest.Ruleset.Version)
	return worker.Run(ctx)
}

// waitForSchema waits until the ledger-init step has applied the migrations of
// this version, which include the grants of the detect role. The detection
// service never migrates the ledger itself: its role cannot.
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
			return errors.New("The ledger did not reach the schema that the detection service needs within 5 minutes. Check that the ledger-init step finished.")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// keepAlive touches the health file while the process runs and the worker loop
// has looked at the queue lately. A long analysis does not stop the loop from
// being counted: the worker beats at the start and the end of each job, and the
// job heartbeat to the ledger runs on its own.
func keepAlive(ctx context.Context, worker *detect.Worker) {
	path := envOrDefault("FARTEX_HEALTH_FILE", healthFile)
	started := time.Now()
	for {
		beat := worker.LastBeat()
		// While a job runs, the worker cannot beat. A job has at most the engine
		// timeout, so the file is also fresh while the process is younger than
		// that or the last beat is recent.
		if time.Since(beat) < healthMaxAge || (time.Since(started) < healthMaxAge) || worker.Busy() {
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
