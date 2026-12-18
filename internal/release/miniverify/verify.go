// Package miniverify implements the Fartex minisign signature format.
package miniverify

import (
	"bytes"
	"errors"
	"strconv"
	"strings"

	"aead.dev/minisign"
)

const MaxSignatureSize = 4096

// Verify checks a manifest against the supplied public key. The caller owns key selection.
func Verify(root string, sums, signature []byte, version, channel string) error {
	var key minisign.PublicKey
	if key.UnmarshalText([]byte(root)) != nil || key.String() != root || key.Algorithm() != minisign.EdDSA {
		return errors.New("invalid minisign release key")
	}
	if len(signature) > MaxSignatureSize {
		return errors.New("oversized minisign signature")
	}
	var sig minisign.Signature
	if sig.UnmarshalText(signature) != nil || sig.Algorithm != minisign.HashEdDSA {
		return errors.New("expected a prehashed ED minisign signature")
	}
	// Reject extra lines and noncanonical base64 that decoders may ignore.
	canonical, err := sig.MarshalText()
	if err != nil || !bytes.Equal(canonical, bytes.ReplaceAll(signature, []byte("\r\n"), []byte("\n"))) {
		return errors.New("malformed minisign signature")
	}
	// Verify checks the key ID, the file (BLAKE2b-512)
	// and the global Ed25519 signature over file signature || trusted comment.
	if !minisign.Verify(key, sums, signature) {
		return errors.New("invalid minisign release signature")
	}
	fields := strings.Split(sig.TrustedComment, " ")
	if len(fields) != 5 || fields[0] != "fartex" || fields[1] != version || fields[2] != channel || fields[4] != "SHA256SUMS" {
		return errors.New("unexpected minisign release comment")
	}
	seconds, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil || seconds <= 0 || strconv.FormatInt(seconds, 10) != fields[3] {
		return errors.New("invalid minisign release timestamp")
	}
	return nil
}
