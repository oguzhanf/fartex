//go:build linux

// fartex-analysis runs one database-backed normalization or detection lane.
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"log"
	"math"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oguzhanf/fartex/internal/analysis"
	"github.com/oguzhanf/fartex/internal/analysis/ocsf"
	"github.com/oguzhanf/fartex/internal/analysis/worker"
	"github.com/oguzhanf/fartex/internal/detect/chainsaw"
	"github.com/oguzhanf/fartex/internal/detect/lakesigma"
	"github.com/oguzhanf/fartex/internal/detect/yara"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/lakequery"
	"github.com/oguzhanf/fartex/internal/ledger"
	"golang.org/x/sys/unix"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string) error {
	kind, role := analysis.KindNormalize, ledger.RoleNormalizer
	if len(args) == 1 && args[0] == "scan" {
		kind, role = analysis.KindScan, ledger.RoleScanner
	} else if len(args) != 0 {
		return errors.New("usage: fartex-analysis [scan]")
	}
	passwordFile := os.Getenv("FARTEX_DB_PASSWORD_FILE")
	config, err := pgxpool.ParseConfig(os.Getenv("FARTEX_DB_URL"))
	if err != nil || config.ConnConfig.User != role || config.ConnConfig.Password != "" || !filepath.IsAbs(passwordFile) {
		return errors.New("analysis requires its service DB role and a password file")
	}
	config.ConnConfig.Password, err = ledger.ReadPasswordFile(passwordFile)
	if err != nil {
		return errors.New("analysis database password is unavailable")
	}
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return errors.New("analysis database configuration is unavailable")
	}
	defer pool.Close()
	db := &ledger.DB{Pool: pool}
	if err := waitForMigration(ctx, db); err != nil {
		return err
	}
	storePath := configuredPath("FARTEX_EVIDENCE_DIR", "/data/evidence")
	store, err := evidence.OpenReadOnly(storePath)
	if err != nil {
		return errors.New("analysis evidence storage is unavailable")
	}
	defer store.Close()
	var brokered *evidence.Store
	if path := os.Getenv("FARTEX_BROKERED_EVIDENCE_DIR"); path != "" {
		old, oldErr := os.Stat(storePath)
		collected, statErr := os.Stat(path)
		if !filepath.IsAbs(path) || oldErr != nil || statErr != nil || os.SameFile(old, collected) {
			return errors.New("analysis requires separate original stores")
		}
		brokered, err = evidence.OpenReadOnly(path)
		if err != nil {
			return errors.New("analysis ordinary brokered storage is unavailable")
		}
		defer brokered.Close()
	}
	lakePath := configuredPath("FARTEX_LAKE_DIR", "/data/lake")
	lake, err := os.OpenRoot(lakePath)
	if err != nil {
		return errors.New("analysis lake storage is unavailable")
	}
	defer lake.Close()
	scratch := configuredPath("FARTEX_SCRATCH_DIR", "/scratch")
	private, err := os.MkdirTemp(scratch, "worker-")
	if err != nil {
		return errors.New("analysis scratch storage is unavailable")
	}
	defer os.RemoveAll(private)
	w := &worker.Worker{DB: db, Store: store, Brokered: brokered, Lake: lake, Scratch: private, ID: ledger.NewID(), Kind: kind,
		LakePressure: measure(lakePath), ScratchPressure: measure(private), Report: func(code string) { log.Print(code) }}
	if kind == analysis.KindNormalize {
		w.Dumper = &chainsaw.Dumper{Binary: "/app/chainsaw"}
	} else {
		w.LakePressure = measure(storePath)
		w.YARA = &yara.Runner{Executable: configuredPath("FARTEX_YARA_EXECUTABLE", "/app/fartex-yara"), ScratchDir: private}
		if err := configureSigma(w); err != nil {
			return err
		}
	}
	return w.Run(ctx)
}

func waitForMigration(ctx context.Context, db *ledger.DB) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		var ready bool
		check, stop := context.WithTimeout(ctx, 3*time.Second)
		err := db.QueryRow(check, `SELECT analysis_fleet_ready()`).Scan(&ready)
		stop()
		if err == nil && ready {
			return nil
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err()
			}
			return errors.New("analysis requires coordinated migration 0024")
		}
	}
}

func configureSigma(w *worker.Worker) error {
	socket, keyFile := os.Getenv("FARTEX_LAKE_QUERY_SOCKET"), os.Getenv("FARTEX_LAKE_QUERY_KEY_FILE")
	if socket == "" && keyFile == "" {
		return nil
	}
	if !filepath.IsAbs(socket) || !filepath.IsAbs(keyFile) {
		return errors.New("analysis query IPC configuration is invalid")
	}
	keyText, err := ledger.ReadPasswordFile(keyFile)
	if err != nil {
		return errors.New("analysis query key is unavailable")
	}
	key, err := hex.DecodeString(strings.TrimSpace(keyText))
	if err != nil || len(key) != 32 {
		return errors.New("analysis query key is invalid")
	}
	data, err := os.ReadFile("/app/qualification-sigma.yml")
	if err != nil {
		return errors.New("the synthetic Sigma pack is unavailable")
	}
	pack := lakesigma.RulePack{YAML: data, Version: "2", FieldMapVersion: "m3-qualification/v2",
		SHA256: "2054b8a280d30ee4b387728f20b8e5acb8031200e872d77156b5324fddf2e123"}
	program, report, err := lakesigma.Compile(pack, lakesigma.FieldMap{"Channel": {Key: "channel", Type: analysis.RuleString}})
	if err != nil || report.Loaded != 1 || len(report.Entries) != 1 || program.Rules[0].RuleID != "fartex_m3_sigma_marker" ||
		program.Rules[0].SourceFormat != ocsf.FormatEVTX {
		return errors.New("the synthetic Sigma pack did not match the expected pin")
	}
	if program.Rules[0].RuleDigest != "cd330371cd5a8aeacf606df21ce6a52f74f8d4745d69734aace915cea7112de3" {
		return errors.New("the deployed synthetic Sigma plan did not match its digest")
	}
	w.Sigma = program
	endpoint := (&url.URL{Scheme: "unix", Path: socket}).String()
	w.Query = &lakequery.IPCClient{URL: endpoint, Key: key}
	w.QueryLimits = lakequery.Limits{MaxScanBytes: 256 << 20}
	return nil
}

func configuredPath(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func measure(path string) func(context.Context) analysis.Pressure {
	return func(ctx context.Context) analysis.Pressure {
		var stat unix.Statfs_t
		if ctx.Err() != nil || unix.Statfs(path, &stat) != nil {
			return analysis.Pressure{}
		}
		block := int64(stat.Bsize)
		if block <= 0 || stat.Blocks > uint64(math.MaxInt64/block) || stat.Bavail > stat.Blocks {
			return analysis.Pressure{}
		}
		return analysis.StoragePressure(int64(stat.Bavail)*block, int64(stat.Blocks)*block, analysis.DefaultFreeSpacePercent)
	}
}
