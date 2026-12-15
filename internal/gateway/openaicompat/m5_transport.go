package openaicompat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

var errFixtureEndpoint = errors.New("Invalid compatible fixture endpoint or transport identity.")

// Keep the synthetic profile separate from credentials, DNS, proxies, redirects,
// and pooled connections. Every attempt connects to the exact approved socket.
func (p *Provider) bindFixture(f FixtureProfile, limit int64) error {
	u, err := url.Parse(f.Endpoint)
	if err != nil || f.Endpoint != p.baseURL || f.Endpoint != u.Scheme+"://"+u.Host+"/v1" || f.Capabilities.OutputTokenField != p.tokensField {
		return errFixtureEndpoint
	}
	addr, err := netip.ParseAddrPort(u.Host)
	if err != nil || !addr.Addr().IsLoopback() || addr.Addr().Zone() != "" || addr.Port() == 0 || addr.String() != u.Host {
		return errFixtureEndpoint
	}
	transport := &http.Transport{
		DisableKeepAlives: true, DisableCompression: true, TLSHandshakeTimeout: 10 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if network != "tcp" || address != addr.String() {
				return nil, errFixtureEndpoint
			}
			dialer := net.Dialer{Timeout: 10 * time.Second}
			conn, err := dialer.DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			if conn.RemoteAddr().String() != addr.String() {
				conn.Close()
				return nil, errFixtureEndpoint
			}
			return conn, nil
		},
	}
	revisions := []string{f.Server, f.Weights, f.Quantization, f.Template, f.Parser}
	if f.IsolatedLocal {
		if u.Scheme != "http" || len(f.CertificateDER) != 0 {
			return errFixtureEndpoint
		}
		for _, revision := range revisions {
			if !modelPattern.MatchString(revision) {
				return errFixtureEndpoint
			}
		}
	} else {
		if u.Scheme != "https" || len(f.CertificateDER) == 0 {
			return errFixtureEndpoint
		}
		for _, revision := range revisions {
			if revision != "" {
				return errFixtureEndpoint
			}
		}
		cert, err := x509.ParseCertificate(bytes.Clone(f.CertificateDER))
		if err != nil {
			return errFixtureEndpoint
		}
		roots := x509.NewCertPool()
		roots.AddCert(cert)
		transport.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12, RootCAs: roots,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 || !cs.PeerCertificates[0].Equal(cert) {
					return errFixtureEndpoint
				}
				return nil
			},
		}
	}
	caps := f.Capabilities
	policy, _ := json.Marshal(caps)
	extra := append(revisions, "chat-fixture-v1", string(policy), fmt.Sprintf("%x", sha256.Sum256(f.CertificateDER)))
	p.identity = gateway.NewProviderIdentity(Family, p.baseURL, p.model, extra...)
	p.fixture = &caps
	p.responseLimit = min(limit, defaultMaxResponseBytes)
	p.client = &http.Client{
		Transport:     &fixtureTransport{transport, u.Scheme, u.Host},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return nil
}

type fixtureTransport struct {
	transport    *http.Transport
	scheme, host string
}

func (t *fixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != t.scheme || req.URL.Host != t.host || req.Host != t.host || req.URL.User != nil ||
		(req.URL.RequestURI() != "/v1/chat/completions" && req.URL.RequestURI() != "/v1/models" && req.URL.RequestURI() != "/v1/count_tokens") {
		return nil, errFixtureEndpoint
	}
	return t.transport.RoundTrip(req)
}
