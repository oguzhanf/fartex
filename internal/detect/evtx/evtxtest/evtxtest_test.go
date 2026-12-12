package evtxtest_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/oguzhanf/fartex/internal/detect/evtx"
	"github.com/oguzhanf/fartex/internal/detect/evtx/evtxtest"
)

func samples(t *testing.T) []string {
	dir := os.Getenv("FARTEX_SAMPLES_DIR")
	if dir == "" {
		t.Skip("FARTEX_SAMPLES_DIR is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.evtx"))
	if len(files) == 0 {
		t.Skip("no samples")
	}
	return files
}

func TestBuildMakesAValidLog(t *testing.T) {
	files := samples(t)
	out := filepath.Join(t.TempDir(), "big.evtx")
	if err := evtxtest.Build(files, 400, out); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, _ := f.Stat()
	report, err := evtx.Check(f, info.Size())
	if err != nil || report.GoodChunks != 400 || report.BadChunks != 0 || report.DeclaredChunks != 400 || report.Dirty || report.RecordsSeen == 0 {
		t.Fatalf("report = %+v err = %v", report, err)
	}
	if info.Size() != 4096+400*65536 {
		t.Errorf("size = %d", info.Size())
	}
	// Deterministic: the same input gives the same bytes.
	out2 := filepath.Join(t.TempDir(), "big2.evtx")
	if err := evtxtest.Build(files, 400, out2); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(out)
	b, _ := os.ReadFile(out2)
	if !bytes.Equal(a, b) {
		t.Error("two builds differ")
	}
}

func TestBuildRefusesSizesThatAreNotValid(t *testing.T) {
	files := samples(t)
	out := filepath.Join(t.TempDir(), "x.evtx")
	for _, n := range []int{0, -1, evtxtest.MaxChunks + 1, 65535} {
		if err := evtxtest.Build(files, n, out); err == nil {
			t.Errorf("%d chunks were accepted", n)
		}
	}
	if err := evtxtest.Build(nil, 3, out); err == nil {
		t.Error("no sample was accepted")
	}
	bad := filepath.Join(t.TempDir(), "bad.evtx")
	os.WriteFile(bad, []byte("not a log"), 0o600)
	if err := evtxtest.Build([]string{bad}, 3, out); err == nil {
		t.Error("a sample that is not a log was accepted")
	}
}
