package directory

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"
	"github.com/oguzhanf/fartex/internal/broker"
	c "github.com/oguzhanf/fartex/internal/containment"
)

func TestM6DirectoryADGUIDDN(t *testing.T) {
	// Independent of the recording. Data1, Data2 and Data3 are little endian,
	// Data4 is the eight displayed bytes in order (MS-DTYP 2.3.4).
	const guid = "00112233-4455-6677-8899-aabbccddeeff"
	if got, err := adGUIDDN(guid); err != nil || got != "<GUID=33221100554477668899aabbccddeeff>" {
		t.Fatal("incorrect binary GUID", got, err)
	}
	for _, invalid := range []string{"", guid[1:], strings.ToUpper(guid), guid + "\n",
		"00000000-0000-0000-0000-000000000000", "z" + guid[1:], strings.ReplaceAll(guid, "-", ""), "CN=Example"} {
		if dn, err := adGUIDDN(invalid); err == nil || dn != "" {
			t.Fatal("accepted noncanonical GUID")
		}
	}
}

func TestM6DirectoryADPinnedTransport(t *testing.T) {
	f := newADFixture(t, c.Apply)
	tr := f.scope.transport
	if tr.endpoint != "ldaps://dc1.example.invalid:636" || tr.tls == nil || tr.tls.ServerName != "dc1.example.invalid" ||
		tr.tls.MinVersion < tls.VersionTLS12 || tr.tls.InsecureSkipVerify || tr.tls.RootCAs == nil ||
		tr.tls.RootCAs != tr.handle.roots || tr.tls.VerifyConnection == nil || tr.followReferrals || tr.bind != adBrokerProof {
		t.Fatal("unsafe constructed LDAPS profile")
	}
	leaf := &x509.Certificate{Raw: []byte("synthetic DC certificate")}
	state := tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}
	if tr.tls.VerifyConnection(state) == nil {
		t.Fatal("accepted an unverified chain")
	}
	state.VerifiedChains = [][]*x509.Certificate{{leaf}}
	if tr.tls.VerifyConnection(state) != nil {
		t.Fatal("verified pinned leaf refused")
	}
	leaf.Raw = []byte("different synthetic certificate")
	if tr.tls.VerifyConnection(state) == nil {
		t.Fatal("accepted a different leaf")
	}
	if _, err := newADTransport(nil); err == nil {
		t.Fatal("accepted missing broker handle")
	}
	for _, host := range []string{"", "dc1", "127.0.0.1", "[::1]", ".a.b", "dc1..invalid", "dc1.invalid.",
		"dc1.example.invalid:636", "x@dc1.invalid", "-a.invalid", "a-.invalid", "dc1.invalid/path", "*.example.invalid"} {
		h := *tr.handle
		h.fqdn = host
		if _, err := newADTransport(&h); err == nil {
			t.Errorf("accepted non-FQDN %q", host)
		}
	}
	for name, edit := range map[string]func(*adTransport){
		"plaintext":       func(p *adTransport) { p.endpoint = "ldap://dc1.example.invalid:636" },
		"StartTLS":        func(p *adTransport) { p.endpoint = "ldap://dc1.example.invalid:389?StartTLS" },
		"Global Catalog":  func(p *adTransport) { p.endpoint = "ldaps://dc1.example.invalid:3269" },
		"embedded secret": func(p *adTransport) { p.endpoint = "ldaps://a:b@dc1.example.invalid:636" },
		"different host":  func(p *adTransport) { p.endpoint = "ldaps://dc2.example.invalid:636" },
		"other valid peer": func(p *adTransport) {
			h := *p.handle
			h.fqdn = "dc2.example.invalid"
			*p, _ = newADTransport(&h)
		},
		"other valid pin": func(p *adTransport) {
			h := *p.handle
			h.certPin[0]++
			*p, _ = newADTransport(&h)
		},
		"no pin":             func(p *adTransport) { p.handle.certPin = [32]byte{} },
		"no handle":          func(p *adTransport) { p.handle = nil },
		"other revision":     func(p *adTransport) { p.handle.revision++ },
		"no TLS":             func(p *adTransport) { p.tls = nil },
		"old TLS":            func(p *adTransport) { p.tls.MinVersion = tls.VersionTLS11 },
		"wrong TLS name":     func(p *adTransport) { p.tls.ServerName = "dc2.example.invalid" },
		"unverified":         func(p *adTransport) { p.tls.InsecureSkipVerify = true },
		"no pin callback":    func(p *adTransport) { p.tls.VerifyConnection = nil },
		"system trust":       func(p *adTransport) { p.tls.RootCAs = nil },
		"unregistered roots": func(p *adTransport) { p.tls.RootCAs = x509.NewCertPool() },
		"anonymous":          func(p *adTransport) { p.bind = 0 },
		"simple bind":        func(p *adTransport) { p.bind = 2 },
		"follow referrals":   func(p *adTransport) { p.followReferrals = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newADFixture(t, c.Apply)
			edit(&f.scope.transport)
			if f.scope.matches(f.facts.Intent) {
				t.Fatal("accepted divergent transport")
			}
			f.mustRefuse()
			if f.dials != 0 || f.binds != 0 {
				t.Fatal("invalid profile reached transport")
			}
		})
	}
	t.Run("replaced callback cannot override broker pin", func(t *testing.T) {
		f := newADFixture(t, c.Apply)
		f.peer.PeerCertificates[0].Raw = []byte("wrong certificate")
		f.scope.transport.tls.VerifyConnection = func(tls.ConnectionState) error { return nil }
		f.mustRefuse()
		if f.dials != 0 || f.binds != 0 {
			t.Fatal("substitute callback bypassed registered pin")
		}
	})
}

// Observe timeout and attempt count while using go-ldap's actual encoder.
type adWireClient struct {
	*ldap.Conn
	timeout time.Duration
	calls   atomic.Int32
}

func (w *adWireClient) SetTimeout(d time.Duration) {
	w.timeout = d
	w.Conn.SetTimeout(d)
}

func (w *adWireClient) Modify(req *ldap.ModifyRequest) error {
	w.calls.Add(1)
	return w.Conn.Modify(req)
}

func TestM6DirectoryADWire(t *testing.T) {
	// Fixed BER oracle for LDAPMessage id 1, application 6, GUID DN,
	// SEQUENCE of exactly two changes. Each SET has one full decimal value.
	// The outer length leaves no room for controls or further operations.
	const modify = "\x30\x7c\x02\x01\x01\x66\x77\x04\x27<GUID=67452301ab89de4c8fedcba987654321>\x30\x4c" +
		"\x30\x24\x0a\x01\x01\x30\x1f\x04\x12userAccountControl\x31\x09\x04\x071114624" +
		"\x30\x24\x0a\x01\x00\x30\x1f\x04\x12userAccountControl\x31\x09\x04\x071114626"
	const success = "\x30\x0c\x02\x01\x01\x67\x07\x0a\x01\x00\x04\x00\x04\x00"
	for _, mode := range []string{"success", "comparison failed", "lost reply", "cancel after send", "cancel before send"} {
		t.Run(mode, func(t *testing.T) {
			f := newADFixture(t, c.Apply)
			client, server := net.Pipe()
			defer server.Close()
			defer client.Close()
			w := &adWireClient{Conn: ldap.NewConn(client, true)}
			w.Start()
			defer w.Close()
			conn := adLDAPConn{client: w, stream: client}
			f.wire = conn
			a, i := f.adapter(), f.facts.Intent
			defer a.Close()
			ctx, cancel := context.WithCancel(graphContext(t))
			defer cancel()
			if mode == "cancel before send" {
				cancel()
				if err := conn.Modify(ctx, ldap.NewModifyRequest(f.rec.Address, nil)); !errors.Is(err, errAD) {
					t.Fatal("cancellation before send must refuse")
				}
				if _, err := a.Dispatch(ctx, i); !errors.Is(err, errAD) || f.started.Load() || w.calls.Load() != 0 || f.records != 0 {
					t.Fatal("cancelled request reached delivery")
				}
				return
			}
			if err := server.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				r, err := a.Dispatch(ctx, i)
				if err == nil && c.ValidateDispatchReceipt(i, r) != nil || err != nil && !reflect.DeepEqual(r, c.DispatchReceipt{}) {
					t.Error("unexpected receipt")
				}
				done <- err
			}()
			got := make([]byte, len(modify))
			if _, err := io.ReadFull(server, got); err != nil || !bytes.Equal(got, []byte(modify)) {
				t.Fatalf("unexpected Modify BER %x (%v)", got, err)
			}
			switch mode {
			case "success", "comparison failed":
				reply := success
				if mode == "comparison failed" {
					reply = success[:9] + "\x10" + success[10:] // noSuchAttribute
				}
				if _, err := io.WriteString(server, reply); err != nil {
					t.Fatal(err)
				}
			case "lost reply":
				server.Close()
			case "cancel after send":
				cancel()
				if _, err := server.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
					t.Fatal("client did not close after cancellation", err)
				}
			}
			select {
			case err := <-done:
				if mode == "success" {
					if err != nil || f.records != 1 {
						t.Fatal("missing acknowledgement", err)
					}
				} else if mode == "comparison failed" {
					if err != errAD || f.records != 0 {
						t.Fatal("known comparison failure misclassified", err)
					}
				} else if err != c.ErrDispatchUnresolved || f.records != 0 {
					t.Fatal("ambiguous delivery must remain unresolved", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("Modify did not return")
			}
			if _, err := a.Dispatch(graphContext(t), i); err == nil || f.dials != 1 || f.binds != 1 || w.calls.Load() != 1 || w.timeout != 10*time.Second {
				t.Fatal("replay, retry or incorrect timeout")
			}
		})
	}
}

func TestM6DirectoryADBrokerBoundary(t *testing.T) {
	// dispatchAD trusts broker-only admission and cannot validate signatures.
	// Guard against exposing it (including via a function alias or wrapper).
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	declarations, references := 0, 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch d := n.(type) {
			case *ast.FuncDecl:
				if d.Name.Name == "dispatchAD" && d.Recv == nil {
					declarations++
				}
			case *ast.Ident:
				if d.Name == "dispatchAD" {
					references++ // includes the declaration itself
				}
			}
			return true
		})
	}
	if declarations != 1 || references != 1 || reflect.TypeOf(&AD{}).NumMethod() != 2 ||
		reflect.TypeOf(AD{}).NumField() != 1 || reflect.TypeOf(AD{}).Field(0).IsExported() {
		t.Fatal("AD must expose only the broker capability")
	}
	f := newADFixture(t, c.Apply)
	f.facts.Intent.Grant.SignedBinding[0] ^= 1
	if !validADIntent(f.facts.Intent) {
		t.Fatal("expected structurally valid intent")
	}
	b := broker.ContainmentBroker{Authority: f, Registry: f}
	if _, err := b.OpenContainment(t.Context(), f.facts.Intent.Execution); err == nil || f.started.Load() || f.calls != 0 {
		t.Fatal("broker admitted unsigned operation")
	}
}
