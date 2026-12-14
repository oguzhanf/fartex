// Command check is the offline boundary between the controller and m3exit.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"time"

	"github.com/oguzhanf/fartex/internal/analysis/m3exit"
)

func read(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		os.Exit(1)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 32<<20))
	if err != nil || len(data) == 32<<20 {
		os.Exit(1)
	}
	return data
}

func main() {
	if len(os.Args) != 3 {
		os.Exit(2)
	}
	mode := os.Args[2]
	data := read("/input/ground-truth.json")
	var t m3exit.Truth
	if json.Unmarshal(data, &t) != nil || t.Mode != mode || t.Case != os.Getenv("FXM3_CASE") {
		os.Exit(1)
	}
	var sig, key []byte
	if mode != "synthetic" {
		sig = read("/input/receipt.sig")
		key = read("/owner.pub")
	}
	if m3exit.Verify(mode, t.Case, os.Getenv("FXM3_PORTAL_URL"), sha256.Sum256(data), read("/input/receipt.json"), sig, key, time.Now()) != nil {
		os.Exit(1)
	}
	switch os.Args[1] {
	case "receipt":
	case "reconcile":
		var o m3exit.Observation
		if json.NewDecoder(os.Stdin).Decode(&o) != nil || m3exit.Reconcile(t, o) != nil {
			os.Exit(1)
		}
	default:
		os.Exit(2)
	}
}
