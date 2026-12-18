// Package releasetest builds synthetic minisign envelopes for Go tests only.
package releasetest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"fmt"

	"golang.org/x/crypto/blake2b"
)

// Sign uses the fixture convention of taking the ID from the public key digest.
func Sign(key ed25519.PrivateKey, sums []byte, version, channel string) []byte {
	id := sha256.Sum256(key.Public().(ed25519.PublicKey))
	comment := fmt.Sprintf("fartex %s %s 1800000000 SHA256SUMS", version, channel)
	return Envelope(key, sums, id[:8], "ED", comment)
}

// Envelope encodes test vectors independently of the verifier.
func Envelope(key ed25519.PrivateKey, sums, id []byte, algorithm, comment string) []byte {
	if algorithm == "ED" {
		digest := blake2b.Sum512(sums)
		sums = digest[:]
	}
	sig := ed25519.Sign(key, sums)
	global := ed25519.Sign(key, append(sig, comment...))
	packet := append(append([]byte(algorithm), id...), sig...)
	return fmt.Appendf(nil, "untrusted comment: fixture\n%s\ntrusted comment: %s\n%s\n",
		base64.StdEncoding.EncodeToString(packet), comment, base64.StdEncoding.EncodeToString(global))
}
