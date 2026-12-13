package release

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunnableScriptsHaveExecutableIndexMode(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, ".git")); os.IsNotExist(err) {
		t.Skip("source export has no Git index")
	} else if err != nil {
		t.Fatal(err)
	}

	git := exec.Command("git", "ls-files", "--stage", "-z", "--", ".",
		":(exclude)site", ":(exclude).private", ":(exclude).fartex")
	git.Dir = root
	output, err := git.CombinedOutput()
	if err != nil {
		t.Fatalf("git ls-files --stage: %v\n%s", err, output)
	}

	for _, entry := range strings.Split(strings.TrimSuffix(string(output), "\x00"), "\x00") {
		metadata, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(metadata)
		if !ok || len(fields) != 3 {
			t.Fatalf("invalid Git index entry %q", entry)
		}
		mode := fields[0]
		if mode == "100755" || !strings.HasPrefix(mode, "100") {
			continue
		}
		// The lane sources this library. Other tracked shebang files are programs.
		if path == "scripts/test/m1e/lane-lib.sh" {
			continue
		}

		file, err := os.Open(filepath.Join(root, filepath.FromSlash(path)))
		if os.IsNotExist(err) {
			continue // A sparse checkout may omit tracked files.
		}
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		var prefix [2]byte
		_, err = io.ReadFull(file, prefix[:])
		file.Close()
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			t.Fatalf("read %s: %v", path, err)
		}
		if prefix == [2]byte{'#', '!'} {
			t.Errorf("%s: Git index mode is %s, want 100755", path, mode)
		}
	}
}
