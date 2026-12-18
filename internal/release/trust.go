package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"time"

	"github.com/oguzhanf/fartex/internal/release/miniverify"
)

// ReleasePin is independently authenticated, expiring metadata for SHA256SUMS.
// Neither the clock nor any trust inputs may come from the candidate directory.
type ReleasePin struct {
	Digest  string
	Expires time.Time
}

type VerifyRequest struct {
	Candidate                           string
	Root                                ed25519.PublicKey
	FixtureFingerprint                  string // Caller-supplied consistency check only.
	Channel, Version, OS, Arch, Profile string
	HighWater                           uint64 // Required known sequence. Zero means history is unavailable.
	Pin                                 ReleasePin
	Now                                 time.Time
	// Empty unless a separate recovery decision permits this exact cached digest.
	RecoveryDigest string
}

type VerifiedRelease struct {
	Digest, Launcher, LauncherDigest string
	Sequence, HighWater              uint64
	Recovery                         bool
}

// VerifyRelease authenticates a Task 1 fixture snapshot only. It neither persists
// acceptance nor authorizes execution by path after the snapshot can change.
func VerifyRelease(ctx context.Context, r VerifyRequest) (VerifiedRelease, error) {
	var zero VerifiedRelease
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	// Schema 1 reconstructs every synthetic asset. Never let its caller's
	// fixture root authenticate a production version or channel.
	if r.Channel != "fixture" || !fixtureVersion.MatchString(r.Version) {
		return zero, errors.New("expected a fixture release")
	}
	if len(r.Root) != ed25519.PublicKeySize || fixtureDigest(r.Root) != r.FixtureFingerprint {
		return zero, errors.New("inconsistent fixture key fingerprint")
	}
	if r.HighWater == 0 {
		return zero, errors.New("missing release sequence history")
	}
	if r.Now.IsZero() || r.Pin.Expires.IsZero() || !r.Now.Before(r.Pin.Expires) {
		return zero, errors.New("stale release pin")
	}
	root, err := os.OpenRoot(r.Candidate)
	if err != nil {
		return zero, err
	}
	defer root.Close()
	read := func(name string, limit int64) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
			return nil, errors.New("missing or invalid release file")
		}
		f, err := root.Open(name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		current, err := f.Stat()
		if err != nil || !os.SameFile(info, current) {
			return nil, errors.New("release file replaced")
		}
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil || int64(len(data)) != info.Size() {
			return nil, errors.New("incomplete release file")
		}
		return data, nil
	}
	raw, err := read("SHA256SUMS", 1<<20)
	if err != nil {
		return zero, err
	}
	sig, err := read("SHA256SUMS.minisig", miniverify.MaxSignatureSize)
	if err != nil {
		return zero, err
	}
	id := sha256.Sum256(r.Root)
	packet := append(append([]byte("Ed"), id[:8]...), r.Root...)
	if err := miniverify.Verify(base64.StdEncoding.EncodeToString(packet), raw, sig, r.Version, r.Channel); err != nil {
		return zero, err
	}
	digest := fixtureDigest(raw)
	if digest != r.Pin.Digest {
		return zero, errors.New("release pin mismatch")
	}
	sums, err := ParseSums(string(raw))
	if err != nil {
		return zero, err
	}
	data, err := read("release.json", inventoryByteLimit)
	if err != nil {
		return zero, err
	}
	if sumHex(data) != sums["release.json"] {
		return zero, errors.New("inventory digest mismatch")
	}
	inv, err := DecodeInventory(bytes.NewReader(data))
	if err != nil {
		return zero, err
	}
	if err := ValidateInventory(inv, sums); err != nil {
		return zero, err
	}
	if inv.Channel != r.Channel || inv.Version != r.Version {
		return zero, errors.New("unexpected channel or version")
	}
	recovery := inv.Sequence < r.HighWater
	if recovery && r.RecoveryDigest != digest {
		return zero, errors.New("release below accepted sequence")
	}
	out := VerifiedRelease{Digest: digest, Sequence: inv.Sequence, HighWater: max(inv.Sequence, r.HighWater), Recovery: recovery}
	for _, asset := range inv.Assets {
		b, err := read(asset.Name, asset.Size)
		if err != nil {
			return zero, err
		}
		if int64(len(b)) != asset.Size || sumHex(b) != sums[asset.Name] {
			return zero, errors.New("asset digest mismatch")
		}
		if asset.Role == "launcher" && asset.OS == r.OS && asset.CPU == r.Arch && asset.Profile == r.Profile {
			out.Launcher = asset.Name
			out.LauncherDigest = asset.Digest
		}
	}
	if out.Launcher == "" {
		return zero, errors.New("missing platform launcher")
	}
	return out, nil
}
