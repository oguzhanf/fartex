package ssh

import (
	"context"
	"crypto/ed25519"
	"errors"
	"maps"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/reach"
	protocol "golang.org/x/crypto/ssh"
)

// BrokerDialer binds registered SSH usernames to approved target IDs. Only
// an Ed25519 private key can authenticate these fixed public-key sessions.
func BrokerDialer(users map[string]string) broker.Dialer {
	users = maps.Clone(users)
	return func(ctx context.Context, scope reach.Scope, use func(func(broker.Secret) error) error) (broker.Connection, error) {
		user := users[scope.Target.ID]
		if user == "" {
			return nil, errors.Join(reach.ErrDenied, reach.ErrNoSession)
		}
		var connection Connection
		err := use(func(secret broker.Secret) error {
			return secret.WithBytes(func(data []byte) error {
				private, err := protocol.ParseRawPrivateKey(data)
				key, ok := private.(*ed25519.PrivateKey)
				if err != nil || !ok {
					return errors.Join(reach.ErrDenied, reach.ErrNoSession)
				}
				defer clear(*key)
				signer, err := protocol.NewSignerFromKey(*key)
				if err != nil {
					return errors.Join(reach.ErrDenied, reach.ErrNoSession)
				}
				connection, err = OpenLinux(ctx, scope, user, signer)
				return err
			})
		})
		if connection != nil && err == nil {
			connection = guardedSSHConnection{sshConnection: connection, session: ctx}
		}
		return connection, err
	}
}

type sshConnection = Connection

type guardedSSHConnection struct {
	sshConnection
	session context.Context
}

func (c guardedSSHConnection) ReadArtifact(ctx context.Context, request Request) (*Reply, error) {
	if err := broker.CheckSession(c.session); err != nil {
		return nil, reach.ErrDenied
	}
	return c.sshConnection.ReadArtifact(ctx, request)
}
