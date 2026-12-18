package release

import "github.com/oguzhanf/fartex/internal/release/miniverify"

// PublicKey is the only production release root. Rotate it together with
// both installers after authenticating the replacement independently.
const PublicKey = "RWT9mKORqrZNYsOGjSOubXX4cBr2Rq9PZKy30YjZ4/Mxid4EiJYfMX+L"

// VerifySignature authenticates the original SHA256SUMS bytes and binds
// them to the expected release. The signed time is not a freshness policy.
func VerifySignature(sums, signature []byte, version, channel string) error {
	return miniverify.Verify(PublicKey, sums, signature, version, channel)
}
