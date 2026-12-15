package briefs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"unicode/utf8"
)

type forbiddenRenderer struct{}

func (forbiddenRenderer) Render(context.Context, ExportInput, string) (Artifact, error) {
	panic("external renderer")
}

func TestM7ExportHostileAndRestricted(t *testing.T) {
	r, a, keys := projectionFixture()
	r.Claims[0].Text = "=SUM(1,2)\r\n+X\t-4\x1b[2J\u202e\u200b<script>{{.Secret}} https://example.test/path ../evil.txt"
	r.Claims[0].Qualifiers = []string{"  +cmd", "-7", "@f", "=X", "test,=cmd; +Y"}
	r.Claims[1].Text = "RESTRICTED_SENTINEL"
	v := projected(t, r, "executive_briefing", a, keys[:1], nil)
	in := ExportInput{Version: 7, View: v}
	file, err := Export(t.Context(), in, "txt", forbiddenRenderer{})
	if err != nil || !utf8.Valid(file.Bytes) || file.Filename != "brief-7.txt" || file.MediaType != "text/plain; charset=utf-8" {
		t.Fatal("metadata", err)
	}
	text := string(file.Bytes)
	for _, bad := range []string{"RESTRICTED", "restricted_locator", "<script>", "https://", "example.test", "\r", "\t", "\x1b", "\u202e", "\u200b", "=SUM", "+cmd", "-7", "=X", ",=cmd", "; +Y", "@f"} {
		if strings.Contains(text, bad) {
			t.Fatalf("unsafe %q", bad)
		}
	}
	for _, want := range []string{"[U+001B]", "[U+202E]", "[U+200B]", "{{.Secret}}", "[U+003D]SUM", "Support observation impact@1", "Contrary observation conflict@2", "../evil[U+002E]txt"} {
		if !strings.Contains(text, want) {
			t.Fatal("missing", want)
		}
	}
	deny := func(ctx context.Context, input ExportInput, format string) {
		t.Helper()
		artifact, err := Export(ctx, input, format, forbiddenRenderer{})
		if err == nil || strings.Contains(err.Error(), "RESTRICTED") || len(artifact.Bytes) != 0 || artifact.Filename != "" {
			t.Fatal("export fail closed", format)
		}
	}
	for _, fmt := range []string{"pdf", "docx", "../txt"} {
		deny(t.Context(), in, fmt)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	deny(cancelled, in, "txt")
	in.View.Sections[0].Claims[0].Text = "RESTRICTED_SENTINEL"
	deny(t.Context(), in, "txt")
	for i := 0; i < 4; i++ {
		r.Claims[i].Qualifiers = nil
		for j := 0; j < 32; j++ {
			r.Claims[i].Qualifiers = append(r.Claims[i].Qualifiers, strings.Repeat("Z", 4096))
		}
	}
	deny(t.Context(), ExportInput{Version: 2, View: projected(t, r, "executive_briefing", a, keys[:4], nil)}, "txt")
}

func TestM7ExportVersionAndDigest(t *testing.T) {
	r, a, keys := projectionFixture()
	v := projected(t, r, "executive_briefing", a, keys, nil)
	in := ExportInput{Version: 42, View: v}
	file, err := Export(t.Context(), in, "txt", nil)
	if err != nil || !file.Intact() {
		t.Fatal("integrity", err)
	}
	if !bytes.Contains(file.Bytes, []byte("Version 42\nProduct SHA-256 "+v.Digest+"\n")) || file.Ref.ContentDigest != v.Digest || file.Ref.RendererRevision != "txt-v1" || file.Ref.Format != "txt" || file.Ref.Size != int64(len(file.Bytes)) {
		t.Fatal("manifest")
	}
	sum := sha256.Sum256(file.Bytes)
	if file.Ref.ByteDigest != hex.EncodeToString(sum[:]) {
		t.Fatal("byte digest")
	}
	retry, err := Export(t.Context(), in, "txt", nil)
	if err != nil || retry.Ref != file.Ref || !bytes.Equal(file.Bytes, retry.Bytes) {
		t.Fatal("unstable")
	}
	file.Bytes[0] ^= 1
	if file.Intact() || !retry.Intact() {
		t.Fatal("corrupted byte")
	}
	in.View.TemplateRevision = "other"
	if _, err = Export(t.Context(), in, "txt", nil); err == nil {
		t.Fatal("changed template")
	}
}
