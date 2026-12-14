package ssh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/reach"
)

func TestM2BrokerSSHRechecksBeforeDispatch(t *testing.T) {
	scope := fixtureScope(false)
	execution := reach.Execution{CollectionID: "fixture-collection", JobID: "fixture-job", Worker: "fixture-worker", LeaseGeneration: 1}
	authority := &fixtureBrokerAuthority{execution: execution}
	keyPath := filepath.Join(t.TempDir(), "store-key")
	if err := os.WriteFile(keyPath, make([]byte, 32), 0600); err != nil {
		t.Fatal("write fixture store key")
	}
	state := t.TempDir()
	admin, err := broker.New(state, keyPath, nil, nil)
	if err != nil {
		t.Fatal("open fixture administrator")
	}
	secret := broker.NewSecret([]byte("synthetic-inactive-fixture-key"))
	scope.Target.CredentialRevision, err = admin.Store(scope.Target.CredentialBinding, secret, scope.ExpiresAt)
	secret.Destroy()
	if err != nil {
		t.Fatal("store fixture binding")
	}
	authority.scope = scope
	fixture := &fixtureConnection{scope: scope, source: scope.Target.Source, handle: func(Request) (*Reply, error) {
		return &Reply{}, nil
	}}
	serving, err := broker.New(state, keyPath, authority, map[string]broker.Dialer{
		LinuxProfileID: func(session context.Context, _ reach.Scope, _ func(func(broker.Secret) error) error) (broker.Connection, error) {
			return guardedSSHConnection{sshConnection: fixture, session: session}, nil
		},
	})
	if err != nil {
		t.Fatal("create serving fixture broker")
	}
	capability, err := serving.Open(t.Context(), execution)
	conn, ok := capability.(Connection)
	if err != nil || !ok {
		t.Fatal("open serving fixture broker")
	}
	fields := reflect.Indirect(reflect.ValueOf(conn))
	for i := 0; i < fields.NumField(); i++ {
		field := fields.Field(i)
		if field.CanInterface() && field.Type().Implements(reflect.TypeFor[Connection]()) {
			t.Fatal("the guarded capability exposes its unchecked SSH dispatcher")
		}
	}
	defer conn.Close()
	request := Request{Operation: Audit, Window: Window{Start: scope.WindowStart, End: scope.WindowEnd}}
	if _, err := conn.ReadArtifact(t.Context(), request); err != nil || len(fixture.reads) != 1 {
		t.Fatal("live binding did not reach the fixed SSH dispatcher")
	}
	if err := admin.Revoke(scope.Target.CredentialBinding); err != nil {
		t.Fatal("revoke through separate administrator")
	}
	if _, err := conn.ReadArtifact(t.Context(), request); !errors.Is(err, reach.ErrDenied) || len(fixture.reads) != 1 {
		t.Fatal("fixed SSH dispatcher accepted a revoked binding")
	}
}
