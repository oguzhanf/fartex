package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oguzhanf/fartex/internal/evidence"
)

func TestM2CustodyRecovery(t *testing.T) {
	s := stores{t.TempDir(), t.TempDir()}
	var trust bytes.Buffer
	if err := s.run(t.Context(), "seed", nil, &trust); err != nil {
		t.Fatal(err)
	}
	check := func(op string, data []byte, want bool) {
		t.Helper()
		err := s.run(t.Context(), op, bytes.NewReader(data), nil)
		if (err == nil) != want {
			t.Fatalf("%s success = %t, want %t", op, err == nil, want)
		}
	}
	check("verify", trust.Bytes(), true)
	check("verify", nil, false)
	var anchor publicRecord
	if err := json.Unmarshal(trust.Bytes(), &anchor); err != nil {
		t.Fatal(err)
	}
	anchor.PublicKey[0] ^= 1
	wrongKey, _ := json.Marshal(anchor)
	check("verify", wrongKey, false)
	anchor.PublicKey = nil
	noKey, _ := json.Marshal(anchor)
	check("verify", noKey, false)

	for _, file := range []string{
		filepath.Join(s.collected, evidence.StoredPath(digest(ordinary))),
		filepath.Join(s.restricted, "sealed-originals", evidence.StoredPath(digest(sealed))),
		filepath.Join(s.restricted, "sealed-originals", evidence.StoredPath(anchor.Records.SHA256)),
	} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, valid := range []bool{false, true} {
			data[0] ^= 1
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			check("verify", trust.Bytes(), valid)
		}
	}
	check("withdraw", wrongKey, false)
	check("verify", trust.Bytes(), true)
	check("withdraw", trust.Bytes(), true)
	check("verify", trust.Bytes(), false)
}
