package evtx

import (
	"os"
	"os/exec"
	"testing"
)

func runEngine(t *testing.T, bin, file string) (string, error) {
	cmd := exec.Command(bin, "--no-banner", "hunt", file, "-s", os.Getenv("FARTEX_SIGMA_RULES"), "--mapping", os.Getenv("FARTEX_CHAINSAW_MAPPING"), "--jsonl")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "RUST_BACKTRACE=0"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}
