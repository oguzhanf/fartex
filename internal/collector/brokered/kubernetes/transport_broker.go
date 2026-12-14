package kubernetes

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/reach"
)

const maxBearerSize = 16 << 10

type kubernetesConnection struct {
	ctx      context.Context
	cancel   context.CancelFunc
	info     SessionInfo
	scope    reach.Scope
	endpoint *url.URL
	config   *tls.Config
	use      func(func(broker.Secret) error) error

	mu       sync.Mutex
	peer     net.Conn
	busy     bool
	used     int64
	closed   bool
	closeErr error
}

var _ Connection = (*kubernetesConnection)(nil)

// BrokerDialer binds the API server, service account and permitted reads to
// trusted registration metadata. The caller cannot supply a transport or URL.
func BrokerDialer(registrations map[string]Registration) broker.Dialer {
	registrationsCopy := make(map[string]Registration, len(registrations))
	for id, reg := range registrations {
		reg.CAPEM = bytes.Clone(reg.CAPEM)
		registrationsCopy[id] = reg
	}
	return func(ctx context.Context, scope reach.Scope, use func(func(broker.Secret) error) error) (broker.Connection, error) {
		target := scope.Target
		reg := registrationsCopy[target.ID]
		endpoint, ok := approvedEndpoint(target.Destination)
		roots := x509.NewCertPool()
		if !ok || !reg.valid() || !roots.AppendCertsFromPEM(reg.CAPEM) || target.ProfileID != ProfileID ||
			target.ProfileRevision != ProfileRevision || target.Operation != Operation || target.Peer != reg.Peer() ||
			target.Boundary != reg.Boundary() || target.Source != reg.ClusterID || scope.Limits.Requests <= 0 ||
			scope.Limits.Bytes/scope.Limits.Requests < 1024 {
			return nil, errors.Join(reach.ErrNoSession, reach.ErrDenied)
		}
		tlsConfig := &tls.Config{RootCAs: roots, ServerName: reg.ServerName, MinVersion: tls.VersionTLS12}
		peer, err := dialKubernetes(ctx, endpoint, tlsConfig)
		if err != nil {
			return nil, errors.Join(reach.ErrNoSession, err)
		}
		var expiry time.Time
		err = use(func(secret broker.Secret) error {
			return secret.WithBytes(func(token []byte) error {
				expiry = bearerExpiry(token, reg)
				if !time.Now().Before(expiry) {
					return reach.ErrDenied
				}
				return nil
			})
		})
		if err != nil {
			_ = peer.Close() // No authentication has been sent.
			return nil, errors.Join(reach.ErrNoSession, reach.ErrDenied)
		}
		deadline := minTime(scope.ExpiresAt, expiry)
		connCtx, cancel := context.WithDeadline(ctx, deadline)
		c := &kubernetesConnection{ctx: connCtx, cancel: cancel, peer: peer, scope: scope, endpoint: endpoint,
			config: tlsConfig, use: use, info: SessionInfo{Registration: reg, Target: target, ExpiresAt: deadline}}
		context.AfterFunc(connCtx, func() { _ = c.Close() })
		return c, nil
	}
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func dialKubernetes(ctx context.Context, endpoint *url.URL, config *tls.Config) (net.Conn, error) {
	port := endpoint.Port()
	if port == "" {
		port = "443"
	}
	dialer := tls.Dialer{Config: config}
	peer, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(endpoint.Hostname(), port))
	if err != nil {
		var verifyErr *tls.CertificateVerificationError
		if errors.As(err, &verifyErr) {
			return nil, reach.ErrDenied
		}
		return nil, errQuery
	}
	return peer, nil
}

func bearerExpiry(token []byte, reg Registration) time.Time {
	if len(token) > maxBearerSize || bytes.IndexAny(token, "\x00\r\n\t ") >= 0 {
		return time.Time{}
	}
	_, rest, ok := bytes.Cut(token, []byte{'.'})
	payload, signature, valid := bytes.Cut(rest, []byte{'.'})
	if !ok || !valid || len(signature) == 0 || bytes.IndexByte(signature, '.') >= 0 {
		return time.Time{}
	}
	data := make([]byte, base64.RawURLEncoding.DecodedLen(len(payload)))
	defer clear(data)
	n, err := base64.RawURLEncoding.Decode(data, payload)
	var claims struct {
		Expiry     int64    `json:"exp"`
		Issuer     string   `json:"iss"`
		Subject    string   `json:"sub"`
		Audience   []string `json:"aud"`
		Kubernetes struct {
			Namespace      string
			ServiceAccount struct{ Name, UID string }
		} `json:"kubernetes.io"`
	}
	if err != nil || json.Unmarshal(data[:n], &claims) != nil || claims.Expiry <= 0 || claims.Issuer != reg.Issuer ||
		claims.Subject != "system:serviceaccount:"+reg.Namespace+":"+reg.ServiceAccount ||
		len(claims.Audience) != 1 || claims.Audience[0] != reg.Audience || claims.Kubernetes.Namespace != reg.Namespace ||
		claims.Kubernetes.ServiceAccount.Name != reg.ServiceAccount || claims.Kubernetes.ServiceAccount.UID != reg.ServiceAccountUID {
		return time.Time{}
	}
	// The pinned API server verifies the JWT signature and upstream validity.
	return time.Unix(claims.Expiry, 0)
}

func (c *kubernetesConnection) Source() string { return c.info.Registration.ClusterID }

func (c *kubernetesConnection) KubernetesSession() SessionInfo {
	info := c.info
	info.Registration.CAPEM = bytes.Clone(info.Registration.CAPEM)
	return info
}

func (c *kubernetesConnection) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		c.cancel()
		if c.peer != nil {
			if err := c.peer.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				c.closeErr = errQuery
			}
			c.peer = nil
		}
	}
	return c.closeErr
}

func (c *kubernetesConnection) readKubernetes(requestCtx context.Context, scope reach.Scope, read apiRead) (sessionResponse, []byte, error) {
	if scope != c.scope {
		return sessionResponse{}, nil, reach.ErrDenied
	}
	limit := min(4<<20, c.scope.Limits.Bytes/c.scope.Limits.Requests)
	a := acquisition{scope: c.scope, endpoint: c.endpoint, reg: c.info.Registration, maxResponse: limit}
	u, err := a.requestURL(read)
	if err != nil {
		return sessionResponse{}, nil, err
	}
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	stop := context.AfterFunc(requestCtx, cancel)
	defer stop()
	c.mu.Lock()
	if c.closed || c.busy || c.used >= c.scope.Limits.Requests || ctx.Err() != nil || requestCtx.Err() != nil {
		c.mu.Unlock()
		return sessionResponse{}, nil, reach.ErrDenied
	}
	c.busy = true
	c.used++
	peer := c.peer
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if peer != nil {
			_ = peer.Close()
		}
		c.peer = nil
		c.busy = false
	}()
	if peer == nil {
		peer, err = dialKubernetes(ctx, c.endpoint, c.config)
		if err != nil {
			return sessionResponse{}, nil, err
		}
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return sessionResponse{}, nil, reach.ErrDenied
		}
		c.peer = peer
		c.mu.Unlock()
	}
	stopPeer := context.AfterFunc(ctx, func() { _ = peer.Close() })
	defer stopPeer()
	deadline, _ := ctx.Deadline()
	if bound, ok := requestCtx.Deadline(); ok {
		deadline = minTime(deadline, bound)
	}
	if err := peer.SetDeadline(deadline); err != nil {
		return sessionResponse{}, nil, errQuery
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return sessionResponse{}, nil, reach.ErrDenied
	}
	req.Close = true
	req.Header.Set("Accept-Encoding", "identity")
	var headers bytes.Buffer
	if err := req.Write(&headers); err != nil {
		return sessionResponse{}, nil, errQuery
	}
	err = c.use(func(secret broker.Secret) error {
		return secret.WithBytes(func(token []byte) error {
			if ctx.Err() != nil || !time.Now().Before(bearerExpiry(token, c.info.Registration)) {
				return reach.ErrDenied
			}
			// Add the bearer only on the verified socket. It never becomes an
			// immutable string or part of an inspectable HTTP request object.
			header := headers.Bytes()
			wire := net.Buffers{header[:len(header)-2], []byte("Authorization: Bearer "), token, []byte("\r\n\r\n")}
			if _, err := wire.WriteTo(peer); err != nil {
				return errQuery
			}
			return nil
		})
	})
	if err != nil {
		return sessionResponse{}, nil, err
	}
	return receiveKubernetes(peer, req, limit)
}

func receiveKubernetes(peer net.Conn, req *http.Request, limit int64) (sessionResponse, []byte, error) {
	wire := &io.LimitedReader{R: peer, N: limit}
	resp, err := http.ReadResponse(bufio.NewReader(wire), req)
	if wire.N == 0 {
		return sessionResponse{}, nil, reach.ErrBounds
	}
	if err != nil {
		return sessionResponse{}, nil, errQuery
	}
	defer func() { _ = peer.Close(); _ = resp.Body.Close() }()
	response := sessionResponse{StatusCode: resp.StatusCode, ContentEncoding: resp.Header.Get("Content-Encoding")}
	if resp.StatusCode != http.StatusOK || (response.ContentEncoding != "" && response.ContentEncoding != "identity") {
		return response, nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if wire.N == 0 || int64(len(data)) == limit {
		return sessionResponse{}, nil, reach.ErrBounds
	}
	if err != nil {
		return sessionResponse{}, nil, errQuery
	}
	return response, data, nil
}
