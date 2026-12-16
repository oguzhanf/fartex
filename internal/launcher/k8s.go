package launcher

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"strings"
)

// ClusterTarget binds both configured names and observed server identities.
type ClusterTarget struct {
	Context, ClusterID, Namespace, Release, InstallID, NamespaceUID string
}

// clusterFixture models a signed render summary, not a Helm package.
// The registry, replica ceiling and migration rules are provisional, awaiting owner.
type clusterFixture struct {
	Target                             ClusterTarget
	Owner, APIImage, WorkerImage       string
	APIReplicas, MaxWorkers, Migration int
	RenderSHA256                       [32]byte
	ClusterAdmin, Ingress              bool
}

func (f clusterFixture) payload() []byte {
	data, _ := json.Marshal(f)
	return data
}

func (f clusterFixture) check(now ClusterTarget, root ed25519.PublicKey, sig []byte, migration int, observed [32]byte) error {
	if len(root) != ed25519.PublicKeySize || !ed25519.Verify(root, f.payload(), sig) ||
		now != f.Target || now.Context == "" || now.ClusterID == "" || now.Namespace == "" || now.NamespaceUID == "" ||
		now.Release == "" || now.InstallID == "" || f.Owner != now.InstallID || f.ClusterAdmin || f.Ingress ||
		observed == ([32]byte{}) || f.RenderSHA256 != observed ||
		f.APIImage != "fixture.invalid/api@sha256:"+strings.Repeat("a", 64) ||
		f.WorkerImage != "fixture.invalid/worker@sha256:"+strings.Repeat("b", 64) ||
		f.APIReplicas != 2 || f.MaxWorkers != 4 || migration < 1 || f.Migration != migration {
		return errors.New("unqualified cluster fixture")
	}
	return nil
}

// fixtureLedger is a serial simulation with a monotonic tick supplied by the
// test controller. The commit map survives changes of leader.
type fixtureLedger struct {
	lease       fixtureLease
	partitioned bool
	committed   map[string]string
}

type fixtureLease struct {
	node         string
	epoch        uint64
	start, until int64
}

var errFixtureLease = errors.New("ledger fixture fenced")

func (l *fixtureLedger) acquire(node string, now int64) (fixtureLease, error) {
	if l.partitioned || node == "" || now < l.lease.until || now+5 <= now || l.lease.epoch+1 == 0 {
		return fixtureLease{}, errFixtureLease
	}
	l.lease = fixtureLease{node: node, epoch: l.lease.epoch + 1, start: now, until: now + 5}
	if l.committed == nil {
		l.committed = make(map[string]string)
	}
	return l.lease, nil
}

func (l *fixtureLedger) write(lease fixtureLease, now int64, id, value string) error {
	if l.partitioned || l.lease != lease || now < l.lease.start || now >= l.lease.until || id == "" {
		return errFixtureLease
	}
	if old, ok := l.committed[id]; ok {
		if old != value {
			return errors.New("ledger fixture retry conflict")
		}
		return nil
	}
	l.committed[id] = value
	return nil
}
