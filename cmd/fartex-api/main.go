package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	assets "github.com/oguzhanf/fartex/deploy/collector"
	"github.com/oguzhanf/fartex/internal/api"
	"github.com/oguzhanf/fartex/internal/auth"
	"github.com/oguzhanf/fartex/internal/briefs"
	"github.com/oguzhanf/fartex/internal/collector"
	"github.com/oguzhanf/fartex/internal/detect/evtx"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/lakequery"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/procsec"
)

const (
	databaseStartupTimeout = 60 * time.Second
	databaseRetryInterval  = 2 * time.Second
	shutdownTimeout        = 5 * time.Second
)

func main() {
	log.SetFlags(0)
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		if err := api.Healthcheck(context.Background(), envOrDefault("FARTEX_LISTEN", "0.0.0.0:7780")); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "login-link" {
		if err := loginLink(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "operator" {
		if err := operatorCommand(context.Background(), os.Stdout, os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var err error
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "migrate":
			err = migrateCommand(ctx, os.Stdout)
		case "migrate-analysis":
			err = migrateAnalysisCommand(ctx, os.Stdout)
		default:
			err = run(ctx)
		}
	} else {
		err = run(ctx)
	}
	stop()
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	return runWithBriefs(ctx, briefResources{})
}

// Provisional, awaiting owner. Fixture callers own the two NOLOGIN role
// pools and key. The kit provisions none of these resources.
type briefResources struct {
	lane, queue *ledger.DB
	key         []byte
}

func (b briefResources) validate(ctx context.Context) error {
	if b.lane == nil && b.queue == nil && len(b.key) == 0 {
		return nil
	}
	hasRole := func(db *ledger.DB, role string) bool {
		var current string
		return db != nil && db.Pool != nil && db.QueryRow(ctx, "SELECT current_user").Scan(&current) == nil && current == role
	}
	if len(b.key) < sha256.Size || !hasRole(b.lane, ledger.RoleBriefs) ||
		!hasRole(b.queue, ledger.RoleBriefWorker) || b.lane.Pool == b.queue.Pool {
		return errors.New("Fartex requires separate brief and queue roles and a signing key.")
	}
	return nil
}

func projectUpdate(ctx context.Context, slot briefs.Slot) (briefs.ProductView, error) {
	if err := ctx.Err(); err != nil {
		return briefs.ProductView{}, err
	}
	// Claim projected the view against the current stream. Verify its seal
	// and plain draft before handing it back for the ledger's recheck.
	if _, err := briefs.DraftPlain(slot.View); err != nil {
		return briefs.ProductView{}, err
	}
	return slot.View, nil
}

func runWithBriefs(ctx context.Context, resources briefResources) error {
	if err := resources.validate(ctx); err != nil {
		return err
	}
	startedAt := time.Now()
	databaseURL := os.Getenv("FARTEX_DB_URL")
	if databaseURL == "" {
		return errors.New("The database connection is missing. Start Fartex with the launcher to set FARTEX_DB_URL.")
	}
	// The password comes from a secret file that is read once. The process is made
	// non-dumpable right after, before anything else can start.
	password, err := procsec.LoadSecret(os.Getenv("FARTEX_DB_PASSWORD_FILE"))
	if err != nil {
		return errors.New("The database password file could not be read. Restart Fartex with the launcher.")
	}
	database, err := ledger.OpenWithPassword(ctx, databaseURL, password)
	if err != nil {
		return errors.New("The database connection settings are invalid. Restart Fartex with the launcher.")
	}
	defer database.Close()

	listener, err := net.Listen("tcp", envOrDefault("FARTEX_LISTEN", "0.0.0.0:7780"))
	if err != nil {
		return errors.New("Fartex could not open its listening address. Check that the address is valid and the port is available.")
	}
	defer listener.Close()

	legacyDir := envOrDefault("FARTEX_EVIDENCE_DIR", "/data/evidence")
	store, err := evidence.NewStore(legacyDir)
	if err != nil {
		return errors.New("Fartex could not open its evidence directory. Check that the evidence volume is mounted and writable, and that FARTEX_EVIDENCE_DIR is correct.")
	}
	defer store.Close()
	stagingDir := os.Getenv("FARTEX_IMPORT_STAGING_DIR")
	brokeredDir := os.Getenv("FARTEX_BROKERED_EVIDENCE_DIR")
	if err := distinctEvidenceDirectories(legacyDir, stagingDir, brokeredDir); err != nil {
		return err
	}
	var staging *api.ImportStaging
	if stagingDir != "" {
		staging, err = api.OpenImportStaging(stagingDir)
		if err != nil {
			return errors.New("Fartex could not open the private import staging directory.")
		}
		defer staging.Close()
	}
	var brokeredStore *evidence.Store
	if brokeredDir != "" {
		brokeredStore, err = evidence.OpenReadOnly(brokeredDir)
		if err != nil {
			return errors.New("Fartex could not open the ordinary brokered evidence store.")
		}
		defer brokeredStore.Close()
	}
	// Adding evidence checks, under a lock, that the file is still stored. The
	// collector shares the volume and may discard a file it no longer needs.
	database.SetBlobCheck(func(_ context.Context, hash string) (bool, error) { return store.HasBlob(hash), nil })
	// A new evidence file that starts with the event-log magic is queued for analysis.
	database.SetEvtxCheck(evtx.StoreCheck(store))
	profiles, err := collector.LoadProfiles(assets.Files)
	if err != nil {
		return errors.New("The built-in collection profiles are not valid. Rebuild the Fartex API image.")
	}

	handler := api.NewServer(database, envOrDefault("FARTEX_PORTAL_DIR", "/app/portal"), startedAt)
	handler.SetAllowedHosts(api.ParseAllowedHosts(os.Getenv("FARTEX_ALLOWED_HOSTS")))
	reader, lakeRoot := configuredEventReader(database)
	if lakeRoot != nil {
		defer lakeRoot.Close()
	}
	handler.SetBackend(api.Backend{
		Auth:             &auth.Service{Store: database},
		Ledger:           database,
		BriefLane:        resources.lane,
		BriefKey:         resources.key,
		Evidence:         store,
		ImportStaging:    staging,
		BrokeredEvidence: brokeredStore,
		Profiles:         profiles,
		ModelStatusDir:   os.Getenv("FARTEX_MODEL_STATUS_DIR"),
		EventReader:      reader,
	})
	// These limits suit small requests. The routes that stream (event stream,
	// uploads and downloads of evidence) replace them with per-route deadlines.
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	defer shutDown(server)
	startupCtx, cancelStartup := context.WithCancel(ctx)
	defer cancelStartup()
	if staging != nil {
		stagingDone := make(chan struct{})
		go func() {
			defer close(stagingDone)
			staging.Maintain(startupCtx, database)
		}()
		defer func() {
			cancelStartup()
			<-stagingDone
		}()
	}

	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(listener) }()
	bootstrapDone := make(chan error, 1)
	go func() { bootstrapDone <- bootstrap(startupCtx, database, handler) }()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-serverDone:
			if errors.Is(err, http.ErrServerClosed) || ctx.Err() != nil {
				return nil
			}
			return errors.New("Fartex could not keep serving requests. Restart Fartex and check that its port is available.")
		case err := <-bootstrapDone:
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				return err
			}
			bootstrapDone = nil
			if resources.queue != nil {
				workerDone := make(chan struct{})
				go func() {
					defer close(workerDone)
					if err := briefs.RunUpdateWorker(startupCtx, resources.queue, projectUpdate, ledger.NewID()); err != nil && startupCtx.Err() == nil {
						log.Print("Scheduled brief drafts are unavailable.")
					}
				}()
				defer func() {
					cancelStartup()
					<-workerDone
				}()
			}
		}
	}
}

func configuredEventReader(database *ledger.DB) (api.EventReader, *os.Root) {
	dir, socket := os.Getenv("FARTEX_LAKE_DIR"), os.Getenv("FARTEX_LAKE_QUERY_SOCKET")
	keyFile := os.Getenv("FARTEX_LAKE_QUERY_KEY_FILE")
	if dir == "" && socket == "" && keyFile == "" {
		return nil, nil
	}
	if !filepath.IsAbs(dir) || !filepath.IsAbs(socket) || !filepath.IsAbs(keyFile) {
		log.Print("Event search is unavailable because lake query configuration is incomplete.")
		return nil, nil
	}
	keyText, err := ledger.ReadPasswordFile(keyFile)
	key, decodeErr := hex.DecodeString(keyText)
	if err != nil || decodeErr != nil || len(key) != 32 {
		log.Print("Event search is unavailable because its IPC key could not be read.")
		return nil, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		clear(key)
		log.Print("Event search is unavailable because its lake directory could not be opened.")
		return nil, nil
	}
	endpoint := (&url.URL{Scheme: "unix", Path: socket}).String()
	cursorKey := sha256.Sum256(append([]byte("fartex-lake-api-cursor/v1\x00"), key...))
	return &lakequery.Client{Broker: &lakequery.Broker{
		Authority: database, Root: root, CursorKey: cursorKey[:],
		Engine: &lakequery.IPCClient{URL: endpoint, Key: key},
		// Leave room in the 384 MiB query tmpfs for spill and metadata, and
		// reserve the rest of its 1 GiB cgroup for the process and DuckDB.
		Limits:        lakequery.Limits{MaxScanBytes: 256 << 20},
		RecordRefusal: database.RecordQueryRefusal,
	}}, root
}

// Keep optional capabilities on distinct volumes or directory trees.
func distinctEvidenceDirectories(legacy, staging, brokered string) error {
	if staging == "" && brokered == "" {
		return nil
	}
	var used []string
	for _, dir := range []string{legacy, staging, brokered} {
		if dir == "" {
			continue
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return errors.New("Fartex could not resolve the configured evidence directories.")
		}
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return errors.New("Fartex could not resolve the configured evidence directories.")
		}
		for _, prev := range used {
			if containsDirectory(prev, real) || containsDirectory(real, prev) {
				return errors.New("Fartex requires separate legacy evidence, brokered evidence and import staging directories.")
			}
		}
		used = append(used, real)
	}
	return nil
}

func containsDirectory(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func bootstrap(ctx context.Context, database *ledger.DB, handler *api.Server) error {
	if err := waitForDatabase(ctx, database, databaseStartupTimeout, databaseRetryInterval); err != nil {
		return errors.New("Fartex could not reach the database within 60 seconds. Check that the database is running and restart Fartex.")
	}
	schemaVersion, err := ledger.LatestSchemaVersion()
	if err != nil {
		return errors.New("Fartex could not read the ledger migrations. Rebuild the Fartex API image.")
	}
	// The api connects as its own role, which cannot change the schema. The
	// one-shot ledger-init step migrates; the api only waits for its result.
	if err := waitForSchema(ctx, database, schemaVersion, schemaWaitTimeout, schemaCheckInterval); err != nil {
		return err
	}
	// Expired sign-in links and ended sessions are of no use. A failure here is
	// not fatal: the rows are harmless, and the next start tries again.
	if links, sessions, err := database.PurgeExpired(ctx, time.Now().UTC()); err != nil {
		log.Printf("Fartex could not remove expired sign-in links and sessions: %v", err)
	} else if links+sessions > 0 {
		log.Printf("Fartex removed %d expired sign-in links and %d ended sessions.", links, sessions)
	}
	handler.MarkMigrationsApplied(schemaVersion)
	return nil
}

func waitForDatabase(ctx context.Context, database *ledger.DB, timeout, retry time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(retry)
	defer ticker.Stop()

	for ctx.Err() == nil {
		attempt, cancelAttempt := context.WithTimeout(ctx, retry)
		err := database.Ping(attempt)
		cancelAttempt()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return ctx.Err()
}

func shutDown(server *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		_ = server.Close()
	}
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// loginLink creates a sign-in link and prints only its token on standard
// output. The launcher builds the URL from it. Nothing else goes to standard
// output, and the token is never logged.
func loginLink(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	database, err := openKitCommandDB(ctx)
	if err != nil {
		return err
	}
	defer database.Close()
	token, err := (&auth.Service{Store: database}).NewLoginLink(ctx)
	if errors.Is(err, auth.ErrOperatorUnavailable) {
		return errors.New("The bootstrap operator is disabled. Use fartex operator link ID for an active operator.")
	}
	if err != nil {
		return errors.New("Fartex could not create a sign-in link. Check that Fartex is running and ready, then try again.")
	}
	_, err = fmt.Fprintln(os.Stdout, token)
	return err
}

func openKitCommandDB(ctx context.Context) (*ledger.DB, error) {
	databaseURL := os.Getenv("FARTEX_DB_URL")
	if databaseURL == "" {
		return nil, errors.New("The database connection is missing. Run this command inside the Fartex api container.")
	}
	password, err := procsec.LoadSecret(os.Getenv("FARTEX_DB_PASSWORD_FILE"))
	if err != nil {
		return nil, errors.New("The database password file could not be read. Run this command inside the Fartex api container.")
	}
	database, err := ledger.OpenWithPassword(ctx, databaseURL, password)
	if err != nil {
		return nil, errors.New("The database connection settings are invalid. Restart Fartex with the launcher.")
	}
	return database, nil
}
