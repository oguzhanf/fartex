package release

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aead.dev/minisign"
	"github.com/oguzhanf/fartex/internal/release/miniverify"
	"github.com/oguzhanf/fartex/internal/release/releasetest"
)

func TestReleaseSignature(t *testing.T) {
	pin, err := base64.StdEncoding.DecodeString(PublicKey)
	if err != nil || len(pin) != 42 || string(pin[:2]) != "Ed" || binary.LittleEndian.Uint64(pin[2:10]) != 0x624DB6AA91A398FD {
		t.Fatal("unexpected release key")
	}
	// Simulate an installation's random 32-byte approval secret being
	// repurposed as an Ed25519 seed. Never read an installation key.
	var approval [ed25519.SeedSize]byte
	if _, err := rand.Read(approval[:]); err != nil {
		t.Fatal(err)
	}
	key := ed25519.NewKeyFromSeed(approval[:])
	pub := key.Public().(ed25519.PublicKey)
	// Deliberately collide with the release ID. Even a trusted local approval
	// signer cannot authenticate a release by copying the public ID.
	id := pin[2:10]
	root := base64.StdEncoding.EncodeToString(append(bytes.Clone(pin[:10]), pub...))
	sums := []byte(strings.Repeat("a", 64) + "  launcher\n")
	const comment = "fartex 1.2.3 stable 1800000000 SHA256SUMS"
	sign := func(alg, text string) []byte {
		return releasetest.Envelope(key, sums, id, alg, text)
	}
	valid := sign("ED", comment)
	if err := miniverify.Verify(root, sums, valid, "1.2.3", "stable"); err != nil {
		t.Fatal(err)
	}
	if VerifySignature(sums, valid, "1.2.3", "stable") == nil {
		t.Fatal("accepted local key as release signer")
	}
	reject := func(name, key string, data, sig []byte) {
		t.Helper()
		if miniverify.Verify(key, data, sig, "1.2.3", "stable") == nil {
			t.Errorf("accepted %s", name)
		}
	}
	reject("placeholder", "RWQ_REPLACE_WITH_PROJECT_PUBLIC_KEY", sums, valid)
	reject("extra key line", root+"\nextra", sums, valid)
	reject("oversized signature", root, sums, bytes.Replace(valid, []byte("fixture"), bytes.Repeat([]byte("a"), 4096), 1))
	reject("changed sums", root, bytes.TrimSpace(sums), valid)
	reject("wrong ID", root, sums, releasetest.Envelope(key, sums, make([]byte, 8), "ED", comment))
	reject("unknown algorithm", root, sums, sign("XX", comment))
	reject("legacy Ed signature", root, sums, sign("Ed", comment))
	reject("raw signature", root, sums, ed25519.Sign(key, sums))
	reject("truncated signature", root, sums, valid[:len(valid)-8])
	reject("extra line", root, sums, append(bytes.Clone(valid), '\n'))
	reject("embedded newline", root, sums, append(append(bytes.Clone(valid[:len(valid)-8]), '\n'), valid[len(valid)-8:]...))
	reject("edited timestamp", root, sums, bytes.Replace(valid, []byte(" 1800"), []byte(" 1900"), 1))
	lines := bytes.Split(valid, []byte("\n"))
	lines[3] = bytes.Split(sign("Ed", comment), []byte("\n"))[3]
	reject("swapped global signature", root, sums, bytes.Join(lines, []byte("\n")))
	for _, text := range []string{
		"other 1.2.3 stable 1800000000 SHA256SUMS",
		"fartex 1.2.4 stable 1800000000 SHA256SUMS",
		"fartex 1.2.3 beta 1800000000 SHA256SUMS",
		"fartex 1.2.3 stable 1800000000 launcher",
		"fartex 1.2.3 stable +1 SHA256SUMS",
		"fartex 1.2.3 stable 0 SHA256SUMS",
		"fartex 1.2.3 stable 001 SHA256SUMS",
		"fartex 1.2.3 stable -1 SHA256SUMS",
		"fartex 1.2.3 stable 99999999999999999999 SHA256SUMS",
		"fartex 1.2.3 stable 9223372036854775808 SHA256SUMS",
		"fartex 1.2.3 stable  SHA256SUMS",
		comment + " extra", "", strings.Replace(comment, " ", "  ", 1),
	} {
		reject("signed comment "+text, root, sums, sign("ED", text))
	}
}

func TestMinisignFixture(t *testing.T) {
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", "minisign", name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	_, root, ok := strings.Cut(string(read("test.pub")), "\n")
	if !ok {
		t.Fatal("missing minisign public key")
	}
	root = strings.TrimSpace(root)
	sums := read("SHA256SUMS")
	if string(sums) != sumHex([]byte("abc"))+"  fartex-linux-amd64\n" {
		t.Fatal("unexpected manifest bytes")
	}
	raw := read("SHA256SUMS.minisig")
	var sig minisign.Signature
	if err := sig.UnmarshalText(raw); err != nil {
		t.Fatal(err)
	}
	if sig.Algorithm != minisign.HashEdDSA || sig.TrustedComment != "fartex 1.2.3 stable 1800000000 SHA256SUMS" {
		t.Fatal("unexpected minisign algorithm or trusted comment")
	}
	if encoded, err := sig.MarshalText(); err != nil || !bytes.Equal(encoded, raw) {
		t.Fatalf("minisign signature did not round-trip byte for byte: %v", err)
	}
	if err := miniverify.Verify(root, sums, raw, "1.2.3", "stable"); err != nil {
		t.Fatal(err)
	}
	if VerifySignature(sums, raw, "1.2.3", "stable") == nil {
		t.Fatal("production verifier trusted the disposable signer")
	}
	if miniverify.Verify(root, bytes.TrimSuffix(sums, []byte("\n")), raw, "1.2.3", "stable") == nil {
		t.Fatal("verified manifest without its signed final newline")
	}
}

// Run only with an explicitly selected minisign 2.x binary. Keys are
// generated inside the test directory and never read from the user's home.
func TestReleaseSignatureCLI(t *testing.T) {
	cli := os.Getenv("FARTEX_TEST_MINISIGN")
	if cli == "" {
		t.Skip("set FARTEX_TEST_MINISIGN to the minisign 2.x executable for interoperability")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), cli, args...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir}
		if err := cmd.Run(); err != nil {
			t.Fatalf("minisign %s: %v", args[0], err)
		}
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	sums := []byte(strings.Repeat("b", 64) + "  launcher\n")
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), sums, 0600); err != nil {
		t.Fatal(err)
	}
	run("-G", "-E", "-W", "-p", "test.pub", "-s", "test.key")
	_, root, _ := strings.Cut(string(read("test.pub")), "\n")
	run("-S", "-s", "test.key", "-m", "SHA256SUMS", "-x", "SHA256SUMS.minisig", "-t", "fartex 1.2.3 stable 1800000000 SHA256SUMS")
	sig := read("SHA256SUMS.minisig")
	if err := miniverify.Verify(strings.TrimSpace(root), sums, sig, "1.2.3", "stable"); err != nil {
		t.Fatal(err)
	}
	if VerifySignature(sums, sig, "1.2.3", "stable") == nil {
		t.Fatal("accepted CLI test signer as production")
	}
}
