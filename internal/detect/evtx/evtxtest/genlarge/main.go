// Command genlarge writes a large, valid Windows event log made of real chunks
// of sample logs. Usage: genlarge -out FILE -chunks N sample1.evtx sample2.evtx ...
// The output is deterministic. It is for tests and experiments; the file is
// never part of the repository.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/oguzhanf/fartex/internal/detect/evtx/evtxtest"
)

func main() {
	out := flag.String("out", "", "output file")
	chunks := flag.Int("chunks", 1000, fmt.Sprintf("number of 64 KiB chunks (at most %d)", evtxtest.MaxChunks))
	flag.Parse()
	if *out == "" || flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: genlarge -out FILE -chunks N sample.evtx...")
		os.Exit(2)
	}
	if err := evtxtest.Build(flag.Args(), *chunks, *out); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
