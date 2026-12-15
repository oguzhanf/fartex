package briefs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"

	"github.com/oguzhanf/fartex/internal/safetext"
)

type ExportInput struct {
	Version int64       `json:"version,string"`
	View    ProductView `json:"view"`
}
type Renderer interface {
	Render(context.Context, ExportInput, string) (Artifact, error)
}

const maxBriefText = 256 << 10

func artifactDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (a Artifact) Intact() bool {
	return a.Ref.Format == "txt" && a.MediaType == "text/plain; charset=utf-8" && len(a.Bytes) > 0 && len(a.Bytes) <= maxBriefText &&
		a.Ref.Size == int64(len(a.Bytes)) && a.Ref.ByteDigest == artifactDigest(a.Bytes)
}

// Project already escaped source delimiters and controls. Check each server
// line independently and defang formula starts even after pasted separators.
func exportLine(out *strings.Builder, line string) error {
	p, err := safetext.Project(line, maxBriefText, maxBriefText)
	if err != nil || p.Truncated {
		return errProjection
	}
	boundary := true
	for _, r := range p.String() {
		if boundary && strings.ContainsRune("=+-@＝＋－＠", r) {
			fmt.Fprintf(out, "[U+%04X]", r)
		} else {
			out.WriteRune(r)
		}
		boundary = unicode.IsSpace(r) || strings.ContainsRune(",;|\"'", r)
	}
	out.WriteByte('\n')
	if out.Len() > maxBriefText {
		return errProjection
	}
	return nil
}

// Export is local TXT only. No renderer is invoked for any format.
func Export(ctx context.Context, in ExportInput, format string, _ Renderer) (Artifact, error) {
	if ctx.Err() != nil || format != "txt" || in.Version < 1 || !canonical(in.View) {
		return Artifact{}, errProjection
	}
	draft, err := DraftPlain(in.View)
	if err != nil || len(draft) > maxBriefText {
		return Artifact{}, errProjection
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Version %d\nProduct SHA-256 %s\n", in.Version, in.View.Digest)
	body := strings.TrimPrefix(string(draft), "Deterministic draft — ")
	for line := range strings.SplitSeq(strings.TrimSuffix(body, "\n"), "\n") {
		if ctx.Err() != nil || exportLine(&out, line) != nil {
			return Artifact{}, errProjection
		}
	}
	b := []byte(out.String())
	return Artifact{Ref: ArtifactRef{Format: "txt", RendererRevision: "txt-v1", ContentDigest: in.View.Digest, Size: int64(len(b)), ByteDigest: artifactDigest(b)},
		Filename: fmt.Sprintf("brief-%d.txt", in.Version), MediaType: "text/plain; charset=utf-8", Bytes: b}, nil
}
