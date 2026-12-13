package launcher

import (
	"archive/tar"
	"bytes"
	"io"
	"strings"
)

// evidenceToolRun answers "docker run ... --entrypoint tar|sh ... IMAGE ..." the
// way the real throwaway container does: it reads or replaces the evidence volume.
func (e *fakeEngine) evidenceToolRun(args []string, stdin io.Reader, stdout io.Writer) (string, int, bool) {
	joined := strings.Join(args, " ")
	if args[0] != "run" || !strings.Contains(joined, "fartex-evidence:/data/evidence") {
		return "", 0, false
	}
	if !strings.Contains(joined, "--network none") || !strings.Contains(joined, "--user 65532:65532") || !strings.Contains(joined, "--cap-drop ALL") {
		return "the tool container is not locked down", 1, true
	}
	switch {
	case strings.Contains(joined, "--entrypoint bash"):
		if !strings.Contains(joined, "fartex-evidence:/data/evidence:ro") {
			return "the evidence volume must be mounted read only for a backup", 1, true
		}
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for name, content := range e.evidence {
			_ = tw.WriteHeader(&tar.Header{Name: "./" + name, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg})
			_, _ = tw.Write([]byte(content))
		}
		_ = tw.Close()
		_, _ = stdout.Write(buf.Bytes())
		return "", 0, true
	case strings.Contains(joined, "--entrypoint sh"):
		e.evidence = map[string]string{}
		tr := tar.NewReader(stdin)
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			data, _ := io.ReadAll(tr)
			e.evidence[strings.TrimPrefix(h.Name, "./")] = string(data)
		}
		return "", 0, true
	}
	return "unexpected run", 1, true
}
