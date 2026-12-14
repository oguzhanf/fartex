// Command fartex-connectors is the service entry point for brokered collection.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/collector/brokered"
	"github.com/oguzhanf/fartex/internal/collector/brokered/kubernetes"
	"github.com/oguzhanf/fartex/internal/collector/brokered/ssh"
	"github.com/oguzhanf/fartex/internal/evidence"
	"github.com/oguzhanf/fartex/internal/ledger"
	"github.com/oguzhanf/fartex/internal/procsec"
	"github.com/oguzhanf/fartex/internal/reach"
)

type databaseConfig struct {
	URL          string `json:"url"`
	PasswordFile string `json:"password_file"`
}

type serviceConfig struct {
	StateDir        string                             `json:"state_dir"`
	KeyFile         string                             `json:"key_file"`
	ConnectorDB     databaseConfig                     `json:"connector_db"`
	CustodyDB       databaseConfig                     `json:"custody_db"`
	ApprovalKeyFile string                             `json:"approval_key_file"`
	CustodyKeyFile  string                             `json:"custody_key_file"`
	CustodyKeyRef   string                             `json:"custody_key_ref"`
	RestrictedDir   string                             `json:"restricted_dir"`
	EvidenceDir     string                             `json:"evidence_dir"`
	Worker          string                             `json:"worker"`
	SSHUsers        map[string]string                  `json:"ssh_users"`
	SSHOrdinary     map[string]map[string]string       `json:"ssh_ordinary_sha256"`
	Kubernetes      map[string]kubernetes.Registration `json:"kubernetes"`
}

var errConfig = errors.New("connector configuration unavailable or invalid")

// Only an explicitly reviewed digest for this verified source and fixed
// operation may leave restricted custody. A filename alone grants nothing.
func (cfg serviceConfig) sshCustody() brokered.CustodyProfile {
	return brokered.CustodyProfile{
		ID: ssh.LinuxProfileID, Revision: ssh.ProfileRevision,
		Classify: func(item reach.Item) reach.Classification {
			if !evidence.ValidHash(item.SHA256) || cfg.SSHOrdinary[item.Source][item.ObjectKey] != item.SHA256 {
				return reach.Uncertain
			}
			if item.ObjectKey == "journal" && item.OriginalName == "journal.export" ||
				item.ObjectKey == "audit" && item.OriginalName == "audit.log" {
				return reach.Ordinary
			}
			return reach.Uncertain
		},
	}
}

const readyFile = "/run/private/ready"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Getenv("FARTEX_CONNECTORS_CONFIG_FILE"), os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, configFile string, args []string, input io.Reader, output io.Writer) error {
	command := "serve"
	if len(args) != 0 {
		command = args[0]
	}
	var expires time.Time
	var err error
	switch {
	case command == "healthcheck" && len(args) == 1:
		if info, err := os.Stat(readyFile); err != nil || !info.Mode().IsRegular() {
			return errors.New("connectors not ready")
		}
		return nil
	case command == "serve" && len(args) <= 1:
	case command == "put" && len(args) == 3:
		expires, err = time.Parse(time.RFC3339, args[2])
		if err != nil || !expires.After(time.Now()) {
			return errors.New("enter an absolute future expiry in RFC3339 format")
		}
	case (command == "delete" || command == "revoke") && len(args) == 2:
	default:
		return errors.New("usage: fartex-connectors [serve | put BINDING EXPIRES_AT | revoke BINDING | delete BINDING]; put reads standard input")
	}
	if err := procsec.SetNonDumpable(); err != nil {
		return errors.New("connector process protection unavailable")
	}
	var cfg serviceConfig
	raw, err := readInputFile(configFile, 1<<20)
	if err != nil {
		return errConfig
	}
	defer clear(raw)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&cfg) != nil || decoder.Decode(new(any)) != io.EOF || cfg.StateDir == "" || cfg.KeyFile == "" {
		return errConfig
	}
	startup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	db, err := openRole(startup, cfg.ConnectorDB, "fartex_connectors")
	if err != nil {
		return err
	}
	defer db.Close()
	var approvalKey []byte
	if command == "serve" {
		raw, err := readInputFile(cfg.ApprovalKeyFile, 4096)
		if err != nil {
			return errConfig
		}
		defer clear(raw)
		approvalKey = bytes.TrimSpace(raw)
		if len(approvalKey) < 32 {
			return errConfig
		}
	}
	policy := reach.GoPolicy{Revision: 1}
	connectorLedger := ledger.NewBrokered(db, policy, approvalKey, evidence.CustodyVerificationKey{})
	incarnation, err := connectorLedger.StoreIncarnation(startup)
	if err != nil {
		return errors.New("credential store ledger identity unavailable")
	}
	var dialers map[string]broker.Dialer
	if command == "serve" {
		dialers = map[string]broker.Dialer{
			ssh.LinuxProfileID: ssh.BrokerDialer(cfg.SSHUsers), kubernetes.ProfileID: kubernetes.BrokerDialer(cfg.Kubernetes),
		}
	}
	keyFile := cfg.KeyFile
	// The installed kit mounts hex secrets. Keep the broker's raw 32-byte
	// key in a private tmpfs file unique to this service or CLI invocation.
	if info, err := os.Stat(keyFile); err == nil && info.Size() == 64 {
		key, err := readConnectorKey(keyFile)
		if err != nil {
			return errConfig
		}
		file, err := os.CreateTemp("/run/private", "broker-*")
		if err != nil {
			clear(key)
			return errConfig
		}
		keyFile = file.Name()
		defer os.Remove(keyFile)
		_, err = file.Write(key)
		clear(key)
		if file.Close() != nil || err != nil {
			return errConfig
		}
	}
	b, err := broker.NewForIncarnation(cfg.StateDir, keyFile, incarnation, connectorLedger.ForBrokerIncarnation(incarnation), dialers)
	if err != nil {
		return errors.New("credential store sealed or unavailable")
	}
	if command != "serve" {
		return changeCredential(b, command, args[1], expires, input, output)
	}
	return serve(ctx, startup, cfg, b, db, policy, approvalKey, output)
}

func openRole(ctx context.Context, cfg databaseConfig, role string) (*ledger.DB, error) {
	failed := errors.New("connector database identity unavailable: " + role)
	if cfg.URL == "" || cfg.PasswordFile == "" {
		return nil, failed
	}
	db, err := ledger.OpenWithPasswordFile(ctx, cfg.URL, cfg.PasswordFile)
	if err != nil {
		return nil, failed
	}
	var name string
	if err := db.QueryRow(ctx, "SELECT current_user").Scan(&name); err != nil || name != role {
		db.Close()
		return nil, failed
	}
	return db, nil
}

func changeCredential(b *broker.Broker, command, binding string, expires time.Time, input io.Reader, output io.Writer) error {
	switch command {
	case "delete":
		return b.Delete(binding)
	case "revoke":
		return b.Revoke(binding)
	default:
		const maxInput = 64 << 10
		raw, err := io.ReadAll(io.LimitReader(input, maxInput+1))
		defer clear(raw)
		if err != nil || len(raw) == 0 || len(raw) > maxInput {
			return errors.New("credential input unavailable or too large")
		}
		secret := broker.NewSecret(raw)
		clear(raw)
		defer secret.Destroy()
		revision, err := b.Store(binding, secret, expires)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(output, revision)
		return err
	}
}

func serve(ctx, startup context.Context, cfg serviceConfig, b *broker.Broker, connectorDB *ledger.DB, policy reach.GoPolicy, approvalKey []byte, output io.Writer) error {
	if cfg.Worker == "" || cfg.RestrictedDir == "" || cfg.EvidenceDir == "" || cfg.EvidenceDir == cfg.RestrictedDir || cfg.CustodyKeyRef == "" || cfg.CustodyKeyFile == "" {
		return errConfig
	}
	custodyDB, err := openRole(startup, cfg.CustodyDB, "fartex_custody")
	if err != nil {
		return err
	}
	defer custodyDB.Close()
	raw, err := readConnectorKey(cfg.CustodyKeyFile)
	if err != nil || len(raw) != ed25519.SeedSize {
		clear(raw)
		return errConfig
	}
	private := ed25519.NewKeyFromSeed(raw)
	clear(raw)
	signer, err := evidence.NewEd25519CustodySigner(cfg.CustodyKeyRef, private)
	public := private.Public().(ed25519.PublicKey)
	clear(private)
	if err != nil {
		return errConfig
	}
	verificationKey := evidence.CustodyVerificationKey{Reference: cfg.CustodyKeyRef, PublicKey: public}
	connectorLedger := ledger.NewBrokered(connectorDB, policy, approvalKey, verificationKey)
	custodyLedger := ledger.NewBrokered(custodyDB, policy, approvalKey, verificationKey)
	restricted, err := evidence.OpenRestrictedStore(cfg.RestrictedDir)
	if err != nil {
		return errors.New("restricted custody store unavailable")
	}
	defer restricted.Close()
	published, err := evidence.OpenAcquisitionStore(cfg.EvidenceDir)
	if err != nil {
		return errors.New("published custody store unavailable")
	}
	defer published.Close()
	worker := brokered.Worker{
		Ledger: connectorLedger, Broker: b, Custody: brokered.NewCustody(published, restricted, signer, custodyLedger, cfg.sshCustody()),
		Profiles: []brokered.Profile{
			{ID: ssh.LinuxProfileID, Revision: ssh.ProfileRevision, Connector: ssh.Linux()},
			{ID: kubernetes.ProfileID, Revision: kubernetes.ProfileRevision, Connector: kubernetes.Connector{}},
		},
		Identity: cfg.Worker, Version: "m2-broker-v1",
	}
	if err := os.WriteFile(readyFile, []byte("ready\n"), 0600); err != nil {
		return errors.New("connector readiness unavailable")
	}
	defer os.Remove(readyFile)
	worker.Run(ctx, func(err error) { _, _ = fmt.Fprintln(output, err) })
	return nil
}

func readConnectorKey(path string) ([]byte, error) {
	raw, err := readInputFile(path, 64)
	if err != nil {
		return nil, errConfig
	}
	if len(raw) == 32 {
		return raw, nil
	}
	defer clear(raw)
	key := make([]byte, 32)
	if n, err := hex.Decode(key, raw); err != nil || n != len(key) {
		clear(key)
		return nil, errConfig
	}
	return key, nil
}

func readInputFile(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errConfig
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		clear(data)
		return nil, errConfig
	}
	return data, nil
}
