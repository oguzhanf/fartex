package collector

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	assets "github.com/oguzhanf/fartex/deploy/collector"
	"github.com/oguzhanf/fartex/internal/collector/vr"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/ledger/ledgertest"
)

func restartUploads() []fakeFile {
	return []fakeFile{
		goodFile("/up/first", "first.bin", "completed"),
		goodFile("/up/second", "second.bin", strings.Repeat("x", vr.SmallFileMax+1)),
	}
}

// The child shares only the disposable schema and the temporary directory.
// Its fake source blocks after one byte on the large-file streaming path.
func runInterruptedCollector(t *testing.T, schema string) {
	config, err := pgxpool.ParseConfig(os.Getenv("FARTEX_TEST_DB_URL"))
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	config.ConnConfig.User = ledger.RoleCollector
	config.ConnConfig.Password = ledgertest.TestRolePassword(ledger.RoleCollector)
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal("could not open collector pool")
	}
	defer pool.Close()
	store, err := evidence.OpenStore(".", evidence.OwnerCollector)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profiles, err := LoadProfiles(assets.Files)
	if err != nil {
		t.Fatal(err)
	}
	source := newFakeVR()
	source.files = restartUploads()
	source.block = map[string]bool{source.files[1].Upload.VfsPath: true}
	w := &Worker{DB: &ledger.DB{Pool: pool}, Store: store, Profiles: profiles, VR: source}
	job, err := w.DB.ClaimJob(t.Context(), []string{JobCollect}, "first")
	if err != nil || job == nil {
		t.Fatal("could not claim the initial job")
	}
	w.runJob(t.Context(), job, "first")
	t.Fatal("expected the second copy to block")
}

func TestCollectorProcessRestartMidTransfer(t *testing.T) {
	const childSchema = "FARTEX_TEST_COLLECTOR_CHILD_SCHEMA"
	if schema := os.Getenv(childSchema); schema != "" {
		runInterruptedCollector(t, schema)
		return
	}
	r := newRig(t)
	if err := r.store.Close(); err != nil {
		t.Fatal(err)
	}
	col := r.request()
	r.vr.files = restartUploads()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestCollectorProcessRestartMidTransfer$")
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), childSchema+"="+r.wdb.Config().ConnConfig.RuntimeParams["search_path"])
	if err := cmd.Start(); err != nil {
		t.Fatal("could not start test collector")
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	tmp := filepath.Join(r.dir, "tmp", evidence.OwnerCollector)
	for {
		select {
		case <-exited:
			t.Fatal("test collector exited before the second copy blocked")
		case <-time.After(10 * time.Millisecond):
		}
		files, err := os.ReadDir(tmp)
		if err == nil && len(files) == 1 {
			if info, err := files[0].Info(); err == nil && info.Size() == 1 {
				break
			}
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal("could not stop the test collector")
	}
	if <-exited == nil {
		t.Fatal("test collector exited cleanly")
	}
	mid := r.get(col.ID)
	first, second := r.vr.files[0].Upload, r.vr.files[1].Upload
	checkpoints, err := r.db.CollectionFiles(ctx, col.ID)
	if err != nil || mid.Status != ledger.StatusTransferring || mid.FlowID == nil || *mid.FlowID != "F.ABCDEF1" ||
		len(checkpoints) != 1 || checkpoints[fileKey(first.VfsPath)].Status != "stored" || mid.Stats.BytesDone != first.Size {
		t.Fatal("expected the original flow and only the first file committed at interruption")
	}
	// Advance only the dead worker's lease, then use the normal claim path.
	tag, err := r.db.Exec(ctx, `UPDATE jobs SET locked_at = now() - interval '1 hour'
		WHERE kind = $1 AND locked_by = 'first' AND status = 'running'`, JobCollect)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("expected one abandoned job")
	}
	store, err := evidence.OpenStore(r.dir, evidence.OwnerCollector)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if files, err := os.ReadDir(tmp); err != nil || len(files) != 0 {
		t.Fatal("collector reopen left the interrupted staging file")
	}
	w := &Worker{DB: r.wdb, Store: store, Profiles: r.worker.Profiles, VR: r.vr}
	job, err := w.DB.ClaimJob(ctx, []string{JobCollect}, "second")
	if err != nil || job == nil || job.Attempts != 2 {
		t.Fatal("replacement worker did not reclaim the interrupted job")
	}
	w.runJob(ctx, job, "second")
	final := r.get(col.ID)
	if final.Status != ledger.StatusDone || final.FlowID == nil || *final.FlowID != *mid.FlowID || r.vr.starts != 0 ||
		final.Stats.FilesDone != 2 || final.Stats.FilesFailed != 0 || final.Stats.BytesDone != first.Size+second.Size ||
		r.vr.readCount(first.VfsPath) != 0 || r.vr.readCount(second.VfsPath) != 1 {
		t.Fatal("expected only the interrupted file to be copied from the original flow")
	}
	files, err := r.db.CollectionFiles(ctx, col.ID)
	if err != nil || len(files) != 2 || len(r.storedFiles()) != 2 ||
		r.count(`SELECT count(*) FROM jobs WHERE kind = $1 AND status = 'done'`, JobCollect) != 1 ||
		r.count(`SELECT count(*) FROM evidence WHERE case_id = $1`, r.caseID) != 2 ||
		r.count(`SELECT count(*) FROM custody_events`) != 2 {
		t.Fatal("unexpected job, checkpoint, object, evidence or custody count")
	}
	for _, upload := range []vr.Upload{first, second} {
		file := files[fileKey(upload.VfsPath)]
		if file.Status != "stored" || file.EvidenceID == nil || file.SizeBytes != upload.Size {
			t.Fatal("missing or incomplete checkpoint")
		}
		entries, valid, err := r.db.Custody(ctx, *file.EvidenceID)
		if err != nil || !valid || len(entries) != 1 || entries[0].Action != "received" || entries[0].PrevHash != upload.SHA256 {
			t.Fatal("expected one consistent receipt anchored to the source digest")
		}
		reader, err := store.OpenRecorded(ctx, upload.SHA256, upload.Size)
		if err != nil {
			t.Fatal("could not verify the recovered object")
		}
		n, err := io.Copy(io.Discard, reader)
		reader.Close()
		if err != nil || n != upload.Size {
			t.Fatal("incomplete or inconsistent recovered object")
		}
	}
}
