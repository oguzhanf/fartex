package briefs

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"testing"
	"time"
)

func TestM7ReleaseBinding(t *testing.T) {
	r, a, k := projectionFixture()
	v := projected(t, r, "executive_briefing", a, k, nil)
	key := bytes.Repeat([]byte{1}, 32)
	p := Preview{ID: "preview", ProposerID: "alice", ApproverID: "bob", Version: 1, PolicyRevision: 3, WorkRevision: 4, View: v, Incarnation: "deployment", ProductDigest: v.Digest, ExpiresAt: r.Cutoff.Add(time.Hour), Artifacts: []ArtifactRef{{Format: "txt", ContentDigest: v.Digest, ByteDigest: r.Key.Digest, Size: 10, RendererRevision: "txt-v1"}}}
	p.BindingDigest = p.Digest()
	b := ReleaseBinding{Preview: p, ApproverID: "bob", DecisionID: "decision", ReleaseID: "issue", KeyID: "fixture"}
	tag, err := b.Sign(key)
	if err != nil || len(tag) != 32 || b.Verify(key, tag) != nil {
		t.Fatal("valid named signature", err)
	}
	raw, _ := json.Marshal(b)
	golden := hmac.New(sha256.New, key)
	golden.Write(append([]byte("fartex/brief-release/v1:"), raw...))
	if !hmac.Equal(tag, golden.Sum(nil)) {
		t.Fatal("release MAC encoding")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("fartex/reach-approval/v1:"))
	mac.Write(raw)
	if b.Verify(key, mac.Sum(nil)) == nil || b.Verify(bytes.Repeat([]byte{2}, 32), tag) == nil || b.Verify(key[:1], tag) == nil {
		t.Fatal("key/domain")
	}
	for name, change := range map[string]func(*ReleaseBinding){
		"wording":    func(x *ReleaseBinding) { x.Preview.View.Sections[0].Claims[0].Text += "!" },
		"citation":   func(x *ReleaseBinding) { x.Preview.View.Sections[0].Claims[0].Support[0].ID = "other" },
		"artifact":   func(x *ReleaseBinding) { x.Preview.Artifacts[0].ByteDigest = "altered" },
		"audience":   func(x *ReleaseBinding) { x.Preview.View.Audience.ID = "other" },
		"recipient":  func(x *ReleaseBinding) { x.Preview.View.Audience.RecipientIDs[0] = "other" },
		"channel":    func(x *ReleaseBinding) { x.Preview.View.Audience.Channel = "mail" },
		"expiry":     func(x *ReleaseBinding) { x.Preview.ExpiresAt = x.Preview.ExpiresAt.Add(time.Second) },
		"signer":     func(x *ReleaseBinding) { x.ApproverID = "other" },
		"policy":     func(x *ReleaseBinding) { x.Preview.PolicyRevision++ },
		"deployment": func(x *ReleaseBinding) { x.Preview.Incarnation = "other" },
		"key_id":     func(x *ReleaseBinding) { x.KeyID = "other" },
		"issue":      func(x *ReleaseBinding) { x.ReleaseID = "other" },
	} {
		var x ReleaseBinding
		if json.Unmarshal(raw, &x) != nil || x.Verify(key, tag) != nil {
			t.Fatal("wire roundtrip")
		}
		change(&x)
		if x.Verify(key, tag) == nil {
			t.Fatal(name)
		}
	}
}
