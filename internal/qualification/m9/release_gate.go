package m9

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"time"

	"github.com/oguzhanf/fartex/internal/release"
)

// Candidate carries fixture verification inputs only. No caller-supplied
// clock, platform or key can stand in for an owner decision.
type Candidate struct {
	Request            release.VerifyRequest
	ReceiptKey         ed25519.PublicKey
	TagSource, Rebuild string
}

// Digest identifies the complete M8 SHA256SUMS snapshot. Evidence identifies
// the gate-specific observation. Sign JSON with Signature set to nil.
type Receipt struct {
	Gate, Status, Lane, Digest, Evidence string
	Issued, Expires                      time.Time
	Closed                               bool
	OpenFindings                         int
	Signature                            []byte
}

type ReleaseVerdict struct {
	Ready    bool
	Blockers []string
	Summary  [sha256.Size]byte
}

// The master requires a live run from M1 onward, including the M8 exit
// alongside its synthetic scale case. M1 subchecks have separate measurements.
var releaseChecks = []struct {
	id   string
	live bool
}{
	{"M0", false}, {"M1", true}, {"M1a", false}, {"M1b", false}, {"M1c", false}, {"M1d", false}, {"M1e", false},
	{"M2", true}, {"M3", true}, {"M4", true}, {"M5", true}, {"M6", true}, {"M7", true}, {"M8", true}, {"M9", true},
	{"live-A", true}, {"live-B", true}, {"live-C", true}, {"safety", false}, {"hostile", false}, {"recovery", false},
	{"replay", false}, {"review-closure", false}, {"newcomer", false}, {"repository-visibility", false},
	{"site-publication", false}, {"tag", false}, {"independent-rebuild", false},
}

var evidenceHash = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func validExit(c Candidate, r Receipt, live bool) bool {
	now := c.Request.Now
	if r.Status != "pass" || r.Digest != c.Request.Pin.Digest || !evidenceHash.MatchString(r.Evidence) ||
		r.Issued.IsZero() || r.Issued.After(now) || !now.Before(r.Expires) ||
		(live && r.Lane != "live") || (!live && r.Lane != "measured" && r.Lane != "live") ||
		r.OpenFindings != 0 || (r.Gate == "review-closure" && !r.Closed) {
		return false
	}
	sig := r.Signature
	r.Signature = nil
	data, err := json.Marshal(r)
	return err == nil && len(c.ReceiptKey) == ed25519.PublicKeySize && ed25519.Verify(c.ReceiptKey, data, sig)
}

// Re-read only the source binding needed for the tag check, authenticating
// both reads against the pin so a replaced inventory cannot supply the source.
func verifiedSource(req release.VerifyRequest) (string, error) {
	v, err := release.VerifyRelease(context.Background(), req)
	if err != nil || v.Recovery {
		return "", errors.New("unverified snapshot")
	}
	root, err := os.OpenRoot(req.Candidate)
	if err != nil {
		return "", err
	}
	defer root.Close()
	f, err := root.Open("SHA256SUMS")
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil || fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != v.Digest {
		return "", errors.New("changed checksums")
	}
	sums, err := release.ParseSums(string(data))
	if err != nil {
		return "", err
	}
	inv, err := root.Open("release.json")
	if err != nil {
		return "", err
	}
	defer inv.Close()
	hash := sha256.New()
	meta, err := release.DecodeInventory(io.TeeReader(inv, hash))
	if err != nil || fmt.Sprintf("%x", hash.Sum(nil)) != sums["release.json"] {
		return "", errors.New("changed inventory")
	}
	return meta.Source, nil
}

// The second tree must independently verify against the very same pin.
// Independent build custody still needs its own signed evidence.
func matchingRebuild(c Candidate) bool {
	a, err := os.Stat(c.Request.Candidate)
	if err != nil {
		return false
	}
	b, err := os.Stat(c.Rebuild)
	if err != nil || os.SameFile(a, b) {
		return false
	}
	req := c.Request
	req.Candidate = c.Rebuild
	_, err = release.VerifyRelease(context.Background(), req)
	return err == nil
}

func EvaluateRelease(c Candidate, receipts []Receipt) (ReleaseVerdict, error) {
	return evaluateRelease(c, receipts, nil)
}

func evaluateRelease(c Candidate, receipts []Receipt, gaps []string) (ReleaseVerdict, error) {
	blockers := []string{"blocked: thresholds unset", "blocked: authenticated release pin missing", "blocked: owner-signed release evidence missing", "blocked: platforms unset"}
	blockers = append(blockers, gaps...)
	var source string
	if c.Request.Candidate == "" {
		blockers = append(blockers, "missing M8 signed inventory")
	} else {
		var err error
		source, err = verifiedSource(c.Request)
		if err != nil {
			blockers = append(blockers, "invalid M8 signed inventory")
		}
	}
	rows := make(map[string][]Receipt)
	for _, r := range receipts {
		rows[r.Gate] = append(rows[r.Gate], r)
	}
	for _, check := range releaseChecks {
		id := check.id
		group := rows[id]
		delete(rows, id)
		switch {
		case len(group) == 0:
			blockers = append(blockers, "missing "+id)
		case len(group) != 1 || !validExit(c, group[0], check.live),
			id == "tag" && source != "" && source != c.TagSource,
			id == "independent-rebuild" && source != "" && !matchingRebuild(c):
			blockers = append(blockers, "invalid "+id)
		}
	}
	if len(rows) > 0 {
		blockers = append(blockers, "unknown gate")
	}
	raw, err := json.Marshal(struct {
		Pin, Tag string
		Records  []Receipt
		Blockers []string
	}{c.Request.Pin.Digest, c.TagSource, receipts, blockers})
	return ReleaseVerdict{Ready: false, Blockers: blockers, Summary: sha256.Sum256(raw)}, err
}

// RepositoryRelease inspects the plan's public evidence paths. A future
// contract still requires independent owner verification. An absent matrix
// leaves every mandatory row visible. Never resolve candidate paths from it.
func RepositoryRelease(repo fs.FS) (ReleaseVerdict, error) {
	if _, err := fs.Stat(repo, "go.mod"); err != nil {
		return ReleaseVerdict{}, err
	}
	const matrix = "docs/qualification/m9/exit-matrix.json"
	var gaps []string
	var records []Receipt
	for _, path := range []string{"deploy/qualification/m9/contract.json", matrix} {
		data, err := fs.ReadFile(repo, path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			gaps = append(gaps, "missing "+path)
		case err != nil:
			return ReleaseVerdict{}, err
		case path == matrix:
			if json.Unmarshal(data, &records) != nil || records == nil {
				records = nil
				gaps = append(gaps, "invalid "+path)
			}
		default:
			gaps = append(gaps, "unverified "+path)
		}
	}
	return evaluateRelease(Candidate{}, records, gaps)
}
