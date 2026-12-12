package evtx

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oguzhanf/fartex/internal/evidence"
)

// build makes a valid log with `declared` chunks of three records and
// `slots-declared` unused zero slots behind them. The first 8 bytes of chunk i
// are replaced for each entry of bad.
func build(declared, slots int, bad map[int][]byte) []byte {
	data := synthLog(declared, 3, slots-declared)
	for i, replacement := range bad {
		off := headerSize + i*chunkSize
		for j := 0; j < 8; j++ {
			data[off+j] = 0
		}
		copy(data[off:], replacement)
	}
	return data
}

func check(t *testing.T, data []byte) (Report, error) {
	t.Helper()
	return Check(bytes.NewReader(data), int64(len(data)))
}

func TestHasMagic(t *testing.T) {
	if !HasMagic([]byte("ElfFile\x00rest")) {
		t.Error("the magic is not accepted")
	}
	for _, head := range [][]byte{nil, []byte("ElfFile"), []byte("elffile\x00"), []byte("this is not an event log"), []byte("ElfChnk\x00")} {
		if HasMagic(head) {
			t.Errorf("%q is accepted as the magic", head)
		}
	}
}

func TestACompleteFileIsAccepted(t *testing.T) {
	report, err := check(t, build(8, 17, nil)) // like a real log: 8 used chunks in 17 slots
	if err != nil || report.DeclaredChunks != 8 || report.Slots != 17 {
		t.Fatalf("report = %+v err = %v", report, err)
	}
	if _, err := check(t, build(0, 0, nil)); err != nil {
		t.Errorf("an empty log is a valid log: %v", err)
	}
}

// The spike showed that Chainsaw reports no error for a cut-off log. The check
// is ours.
func TestACutOffFileIsTruncated(t *testing.T) {
	full := build(8, 8, nil)
	for _, size := range []int{headerSize, headerSize + 1, headerSize + chunkSize*7, len(full) - 1} {
		if _, err := check(t, full[:size]); !errors.Is(err, ErrTruncated) {
			t.Errorf("a file cut at %d bytes gave %v, want ErrTruncated", size, err)
		}
	}
	if _, err := check(t, full[:100]); !errors.Is(err, ErrTruncated) {
		t.Errorf("a file with a cut header gave %v, want ErrTruncated", err)
	}
}

// Some bad chunks are not an error of the whole log: the caller ends the run as
// partial and skips them. No readable chunk at all is damage.
func TestADamagedChunkIsReported(t *testing.T) {
	data := build(4, 4, map[int][]byte{2: []byte("garbage!")})
	report, err := check(t, data)
	if err != nil || report.BadChunks != 1 || report.GoodChunks != 3 || len(report.BadChunkIndexes) != 1 || report.BadChunkIndexes[0] != 2 {
		t.Fatalf("report = %+v err = %v, want no error and one bad chunk (index 2) of four", report, err)
	}
	if report.RecordsSeen != 9 {
		t.Errorf("records seen = %d, want 9 (three good chunks of three records)", report.RecordsSeen)
	}
	// A declared chunk that is all zero is bad too: a used chunk has a header.
	report, err = check(t, build(3, 3, map[int][]byte{0: nil}))
	if err != nil || report.BadChunks != 1 {
		t.Errorf("a zero chunk gave %+v, %v, want one bad chunk", report, err)
	}
	// No readable chunk at all is damage.
	all := map[int][]byte{0: []byte("garbage!"), 1: []byte("garbage!"), 2: nil}
	if _, err := check(t, build(3, 3, all)); !errors.Is(err, ErrDamaged) {
		t.Errorf("a log without a readable chunk gave %v, want ErrDamaged", err)
	}
	// A slot beyond the declared count is not looked at.
	if _, err := check(t, build(2, 4, map[int][]byte{3: []byte("garbage!")})); err != nil {
		t.Errorf("an unused slot made the file damaged: %v", err)
	}
}

func TestAWrongHeaderIsNotAnEventLog(t *testing.T) {
	data := build(1, 1, nil)
	copy(data, "NotElf!\x00")
	if _, err := check(t, data); !errors.Is(err, ErrNotEventLog) {
		t.Errorf("wrong magic gave %v, want ErrNotEventLog", err)
	}
	data = build(1, 1, nil)
	binary.LittleEndian.PutUint32(data[32:], 99) // header size
	if _, err := check(t, data); !errors.Is(err, ErrDamaged) {
		t.Errorf("a wrong header size gave %v, want ErrDamaged", err)
	}
	if _, err := check(t, []byte("this is not an event log")); !errors.Is(err, ErrNotEventLog) {
		t.Errorf("text gave %v, want ErrNotEventLog", err)
	}
	if _, err := check(t, nil); !errors.Is(err, ErrNotEventLog) {
		t.Errorf("an empty file gave %v, want ErrNotEventLog", err)
	}
}

func TestStoreCheckReadsTheFirstBytesOfAStoredFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "evidence")
	store, err := evidence.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	put := func(data []byte) string {
		res, err := store.PutFile(context.Background(), bytes.NewReader(data), 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Release()
		return res.Hash
	}
	check := StoreCheck(store)
	for name, tc := range map[string]struct {
		data []byte
		want bool
	}{
		"event log":  {append([]byte("ElfFile\x00"), 1, 2, 3), true},
		"text":       {[]byte("hello world, this is text"), false},
		"short":      {[]byte("Elf"), false},
		"empty":      {nil, false},
		"almost":     {[]byte("ElfFile!"), false},
		"later only": {append(make([]byte, 100), "ElfFile\x00"...), false},
	} {
		got, err := check(context.Background(), put(tc.data))
		if err != nil || got != tc.want {
			t.Errorf("%s: got %v, %v want %v", name, got, err, tc.want)
		}
	}
	if _, err := check(context.Background(), strings.Repeat("0", 64)); err == nil {
		t.Error("a missing file is an error, not 'not a log'")
	}
}
