// Package kubernetes collects fixed namespaced Kubernetes evidence.
package kubernetes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/broker"
	"github.com/oguzhanf/fartex/internal/reach"
)

const (
	ProfileID       = "brokered:kubernetes-workloads"
	ProfileRevision = 1
	Operation       = "kubernetes-namespaced-events-and-selected-pod-logs"
	eventClass      = "workload-events"
	logClass        = "workload-logs"
	metadataClass   = "pod-metadata"
	auditGap        = "unavailable"
)

var (
	errQuery       = errors.New("Kubernetes read failed")
	errUnavailable = errors.New("Kubernetes record unavailable")
	errIdentity    = errors.New("Kubernetes source identity could not be verified")
	dnsLabel       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	identity       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
)

// Registration is trusted broker metadata from the approved target revision.
// Namespace and service account UIDs must be verified by the issuer outside
// the namespaced reader's permissions, before it supplies this registration.
// LogOverlap approves acquisition of later log bytes through this duration
// after the requested window ends. Those later bytes are excluded from custody.
type Registration struct {
	ClusterID, Namespace, NamespaceUID string
	Pod, PodUID, Container             string
	ServiceAccount, ServiceAccountUID  string
	Issuer, Audience, ServerName       string
	CAPEM                              []byte
	LogOverlap                         time.Duration
}

// Peer is the exact value registered as reach.Target.Peer.
func (r Registration) Peer() string { return r.ServerName + "/" + digest(r.CAPEM) }

// Boundary is the exact value registered as reach.Target.Boundary.
func (r Registration) Boundary() string {
	fields, _ := json.Marshal([]string{r.ClusterID, r.Namespace, r.NamespaceUID,
		r.Pod, r.PodUID, r.Container, r.ServiceAccount, r.ServiceAccountUID,
		r.Issuer, r.Audience, r.LogOverlap.String()})
	return digest(fields)
}

// SessionInfo describes the approved session without exposing its credential.
type SessionInfo struct {
	Registration Registration
	Target       reach.Target
	ExpiresAt    time.Time
}

// Connection is the broker-owned capability for this profile. KubernetesRoundTrip
// applies the approved audience-bound bearer and exchanges one HTTP/1.1 request
// over the supplied, already verified and bounded stream. It must not redial,
// follow redirects, negotiate upgrades or modify the caller's request.
type Connection interface {
	broker.Connection
	Source() string
	KubernetesSession() SessionInfo
	KubernetesRoundTrip(context.Context, io.ReadWriter, *http.Request) (SessionResponse, error)
}

// SessionResponse exposes only the fields needed for evidence admission.
// The broker keeps the authenticated request and all other headers private.
type SessionResponse struct {
	StatusCode      int
	ContentEncoding string
	Body            io.ReadCloser
}

type Connector struct{}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validName(s string) bool {
	if len(s) > 253 || s == "" {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func (r Registration) valid() bool {
	return identity.MatchString(r.ClusterID) && dnsLabel.MatchString(r.Namespace) &&
		identity.MatchString(r.NamespaceUID) && validName(r.Pod) && identity.MatchString(r.PodUID) &&
		dnsLabel.MatchString(r.Container) && validName(r.ServiceAccount) &&
		identity.MatchString(r.ServiceAccountUID) && r.Issuer != "" && r.Audience != "" &&
		validName(r.ServerName) && len(r.CAPEM) > 0 && len(r.CAPEM) <= 64*1024 &&
		r.LogOverlap >= 0 && r.LogOverlap <= 5*time.Minute
}

func approvedEndpoint(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.String() != raw ||
		(net.ParseIP(u.Hostname()) == nil && !validName(u.Hostname())) {
		return nil, false
	}
	if u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, false
		}
	}
	return u, true
}

func (Connector) Collect(ctx context.Context, conn broker.Connection, scope reach.Scope, sink reach.Sink) error {
	session, ok := conn.(Connection)
	if !ok || sink == nil {
		return reach.ErrDenied
	}
	info := session.KubernetesSession()
	reg := info.Registration
	target := scope.Target
	endpoint, endpointOK := approvedEndpoint(target.Destination)
	now := time.Now()
	if !endpointOK || !reg.valid() || target.ProfileID != ProfileID || target.ProfileRevision != ProfileRevision ||
		target.Operation != Operation || info.Target != target || target.Peer != reg.Peer() ||
		target.Boundary != reg.Boundary() || target.Source != reg.ClusterID || session.Source() != reg.ClusterID ||
		!scope.WindowStart.Before(scope.WindowEnd) || scope.WindowEnd.After(scope.ExpiresAt) ||
		!now.Before(scope.ExpiresAt) || !now.Before(info.ExpiresAt) ||
		!now.Before(scope.WindowEnd.Add(reg.LogOverlap)) {
		return reach.ErrDenied
	}
	if scope.Limits.Deadline <= 0 || scope.Limits.Requests <= 0 || scope.Limits.Pages <= 0 ||
		scope.Limits.Objects <= 0 || scope.Limits.Bytes/scope.Limits.Requests < 1024 || scope.Limits.Concurrent <= 0 {
		return reach.ErrBounds
	}
	deadline := now.Add(scope.Limits.Deadline)
	for _, bound := range []time.Time{scope.ExpiresAt, info.ExpiresAt, scope.WindowEnd.Add(reg.LogOverlap)} {
		if bound.Before(deadline) {
			deadline = bound
		}
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	a := newAcquisition(ctx, session, scope, sink, reg)
	a.endpoint = endpoint
	if !a.trustedCA {
		return reach.ErrDenied
	}
	// Event snapshots cannot prove retention or absence of rotated logs.
	// Replay starts at the first page and custody deduplicates exact versions.
	a.gap(reach.GapRetention)
	if err := a.events(); err != nil {
		return a.finish(err)
	}
	return a.finish(a.workload())
}

type apiRead struct {
	method, namespace, resource, name, subresource, container, cursor string
}

type acquisition struct {
	ctx         context.Context
	session     Connection
	scope       reach.Scope
	sink        reach.Sink
	reg         Registration
	endpoint    *url.URL
	roots       *x509.CertPool
	maxResponse int64
	trustedCA   bool
	coverage    reach.Coverage
	objects     int64
}

func newAcquisition(ctx context.Context, session Connection, scope reach.Scope, sink reach.Sink, reg Registration) *acquisition {
	u, _ := approvedEndpoint(scope.Target.Destination)
	roots := x509.NewCertPool()
	trustedCA := roots.AppendCertsFromPEM(reg.CAPEM)
	return &acquisition{ctx: ctx, session: session, scope: scope, sink: sink, reg: reg, endpoint: u, roots: roots, trustedCA: trustedCA,
		maxResponse: min(4<<20, scope.Limits.Bytes/scope.Limits.Requests),
		coverage:    reach.Coverage{State: reach.CoveragePartial, ExpectedClasses: []string{eventClass, logClass, metadataClass}}}
}

func (a *acquisition) requestURL(read apiRead) (*url.URL, error) {
	if read.namespace == "" || read.namespace != a.reg.Namespace || !dnsLabel.MatchString(read.namespace) {
		return nil, reach.ErrDenied
	}
	u := *a.endpoint
	q := url.Values{}
	switch {
	case read.method == http.MethodGet && read.resource == "events" &&
		read.name == "" && read.subresource == "" && read.container == "":
		u.Path = "/apis/events.k8s.io/v1/namespaces/" + read.namespace + "/events"
		q.Set("fieldSelector", "regarding.uid="+a.reg.PodUID)
		q.Set("limit", strconv.FormatInt(min(50, a.scope.Limits.Objects), 10))
		if read.cursor != "" {
			q.Set("continue", read.cursor)
		}
	case read.method == http.MethodGet && read.resource == "pods" && read.name == a.reg.Pod &&
		read.subresource == "" && read.container == "" && read.cursor == "":
		u.Path = "/api/v1/namespaces/" + read.namespace + "/pods/" + read.name
	case read.method == http.MethodGet && read.resource == "pods" && read.name == a.reg.Pod &&
		read.subresource == "log" && read.container == a.reg.Container && read.cursor == "":
		u.Path = "/api/v1/namespaces/" + read.namespace + "/pods/" + read.name + "/log"
		q.Set("container", read.container)
		q.Set("timestamps", "true")
		q.Set("sinceTime", a.scope.WindowStart.UTC().Add(time.Second-time.Nanosecond).Truncate(time.Second).Format(time.RFC3339))
		q.Set("limitBytes", strconv.FormatInt(a.logLimit(), 10))
	default:
		return nil, reach.ErrDenied
	}
	u.RawQuery = q.Encode()
	return &u, nil
}

func (a *acquisition) logLimit() int64 { return min(128<<10, a.maxResponse/2) }

func (a *acquisition) get(read apiRead) ([]byte, error) {
	u, err := a.requestURL(read)
	if err != nil {
		return nil, err
	}
	if err := a.sink.Page(a.ctx); err != nil {
		return nil, err
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	address := net.JoinHostPort(u.Hostname(), port)
	tlsDialer := tls.Dialer{Config: &tls.Config{
		RootCAs: a.roots, ServerName: a.reg.ServerName, MinVersion: tls.VersionTLS12,
	}}
	peer, err := tlsDialer.DialContext(a.ctx, "tcp", address)
	if err != nil {
		var verifyErr *tls.CertificateVerificationError
		if errors.As(err, &verifyErr) {
			return nil, reach.ErrDenied
		}
		return nil, errQuery
	}
	defer peer.Close()
	stop := context.AfterFunc(a.ctx, func() { _ = peer.Close() })
	defer stop()
	if deadline, ok := a.ctx.Deadline(); ok {
		if err := peer.SetDeadline(deadline); err != nil {
			return nil, errQuery
		}
	}

	request, err := http.NewRequestWithContext(a.ctx, read.method, u.String(), nil)
	if err != nil {
		return nil, reach.ErrDenied
	}
	request.Close = true
	request.Header.Set("Accept-Encoding", "identity")
	if err := a.sink.Request(a.ctx); err != nil {
		return nil, err
	}
	wire := &io.LimitedReader{R: peer, N: a.maxResponse}
	stream := struct {
		io.Reader
		io.Writer
	}{wire, peer}
	response, err := a.session.KubernetesRoundTrip(a.ctx, stream, request.Clone(a.ctx))
	if response.Body != nil {
		defer func() {
			_ = peer.Close()
			_ = response.Body.Close()
		}()
	}
	if err != nil || response.Body == nil {
		if wire.N == 0 {
			return nil, reach.ErrBounds
		}
		return nil, errQuery
	}
	a.coverage.SourceLive = true
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden, http.StatusUnauthorized:
		return nil, reach.ErrDenied
	case http.StatusNotFound, http.StatusGone:
		return nil, errUnavailable
	default:
		return nil, errQuery
	}
	if enc := response.ContentEncoding; enc != "" && enc != "identity" {
		return nil, errQuery
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, a.maxResponse))
	if wire.N == 0 || int64(len(data)) == a.maxResponse {
		return nil, reach.ErrBounds
	}
	if err != nil {
		return nil, errQuery
	}
	return data, nil
}

func (a *acquisition) gap(gap string) {
	if !slices.Contains(a.coverage.Gaps, gap) {
		a.coverage.Gaps = append(a.coverage.Gaps, gap)
	}
}

func (a *acquisition) finish(err error) error {
	switch {
	case errors.Is(err, reach.ErrDenied):
		a.gap(reach.GapAccessDenied)
	case errors.Is(err, reach.ErrBounds):
		a.gap(reach.GapTruncated)
	case errors.Is(err, errIdentity):
		a.gap(reach.GapVerificationFailed)
	case errors.Is(err, errUnavailable):
		a.gap(reach.GapUnavailable)
	case err != nil:
		a.gap(reach.GapQueryFailed)
	}
	if len(a.coverage.Gaps) != 0 {
		a.coverage.WindowStart = a.scope.WindowStart
		a.coverage.WindowEnd = a.scope.WindowEnd
	}
	if cpErr := a.sink.Checkpoint(a.ctx, "", a.coverage); cpErr != nil {
		return safeSinkError(cpErr)
	}
	return safeSinkError(err)
}

func safeSinkError(err error) error {
	for _, candidate := range []error{reach.ErrDenied, reach.ErrBounds, reach.ErrUnsupported, errUnavailable, errIdentity} {
		if errors.Is(err, candidate) {
			return candidate
		}
	}
	if err != nil {
		return errQuery
	}
	return nil
}

type sourceWindow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type evidenceRecord struct {
	Format            string       `json:"format"`
	Kind              string       `json:"kind"`
	Cluster           string       `json:"cluster"`
	Namespace         string       `json:"namespace"`
	NamespaceUID      string       `json:"namespace_uid"`
	Pod               string       `json:"pod"`
	PodUID            string       `json:"pod_uid"`
	ObjectUID         string       `json:"object_uid"`
	Container         string       `json:"container,omitempty"`
	Image             string       `json:"image,omitempty"`
	ImageID           string       `json:"image_id,omitempty"`
	ContainerID       string       `json:"container_id,omitempty"`
	PodCreatedAt      *time.Time   `json:"pod_created_at,omitempty"`
	Requested         sourceWindow `json:"requested_window"`
	Covered           sourceWindow `json:"covered_window"`
	ControlPlaneAudit string       `json:"control_plane_audit"`
	Data              []byte       `json:"native_bytes,omitempty"`
}

func (a *acquisition) inWindow(stamp time.Time) bool {
	return !stamp.IsZero() && !stamp.Before(a.scope.WindowStart) && stamp.Before(a.scope.WindowEnd)
}

func (a *acquisition) record(kind, objectUID string, start, last time.Time) evidenceRecord {
	return evidenceRecord{Format: "fartex/kubernetes-evidence/v1", Kind: kind, Cluster: a.reg.ClusterID,
		Namespace: a.reg.Namespace, NamespaceUID: a.reg.NamespaceUID, Pod: a.reg.Pod, PodUID: a.reg.PodUID,
		ObjectUID: objectUID, Requested: sourceWindow{a.scope.WindowStart, a.scope.WindowEnd},
		Covered: sourceWindow{start, last.Add(time.Nanosecond)}, ControlPlaneAudit: auditGap}
}

func (a *acquisition) put(record evidenceRecord) error {
	if a.objects >= a.scope.Limits.Objects {
		return reach.ErrBounds
	}
	data, err := json.Marshal(record)
	if err != nil {
		return errQuery
	}
	item := reach.Item{Source: a.scope.Target.Source, ObjectKey: record.Kind + "/" + digest([]byte(record.ObjectUID)),
		Version: digest(data), OriginalName: record.Kind + ".json", Size: int64(len(data)), SourceTime: record.Covered.Start}
	if err := a.sink.Put(a.ctx, item, bytes.NewReader(data)); err != nil {
		return safeSinkError(err)
	}
	a.objects++
	return nil
}

type objectMeta struct {
	Name, Namespace, UID, ResourceVersion string
	CreationTimestamp                     time.Time
}

type apiEvent struct {
	Metadata                 objectMeta
	Regarding                struct{ Kind, Namespace, Name, UID, FieldPath string }
	EventTime                time.Time
	DeprecatedFirstTimestamp time.Time
	DeprecatedLastTimestamp  time.Time
	Series                   *struct{ LastObservedTime time.Time }
}

func (a *acquisition) events() error {
	read := apiRead{method: http.MethodGet, namespace: a.reg.Namespace, resource: "events"}
	seen := map[string]bool{}
	for {
		data, err := a.get(read)
		if err != nil {
			return err
		}
		var page struct {
			Kind, APIVersion string
			Metadata         struct{ Continue string }
			Items            []json.RawMessage
		}
		if err := json.Unmarshal(data, &page); err != nil || page.Kind != "EventList" || page.APIVersion != "events.k8s.io/v1" {
			return errQuery
		}
		for _, native := range page.Items {
			if err := a.event(native); err != nil {
				return err
			}
		}
		if page.Metadata.Continue == "" {
			return nil
		}
		if len(page.Metadata.Continue) > 2048 || seen[page.Metadata.Continue] {
			return errQuery
		}
		seen[page.Metadata.Continue] = true
		read.cursor = page.Metadata.Continue
	}
}

func (a *acquisition) event(native json.RawMessage) error {
	var e apiEvent
	if err := json.Unmarshal(native, &e); err != nil {
		return errQuery
	}
	if e.Metadata.Namespace != a.reg.Namespace || e.Regarding.Kind != "Pod" || e.Regarding.Namespace != a.reg.Namespace ||
		e.Regarding.Name != a.reg.Pod || e.Regarding.UID != a.reg.PodUID || !identity.MatchString(e.Metadata.UID) ||
		e.Metadata.ResourceVersion == "" {
		return errIdentity
	}
	container := ""
	if path := e.Regarding.FieldPath; path != "" {
		if path != "spec.containers{"+a.reg.Container+"}" {
			return nil
		}
		container = a.reg.Container
	}
	stamps := []time.Time{e.EventTime, e.DeprecatedFirstTimestamp, e.DeprecatedLastTimestamp}
	if e.Series != nil {
		stamps = append(stamps, e.Series.LastObservedTime)
	}
	var first, last time.Time
	for _, t := range stamps {
		if t.IsZero() {
			continue
		}
		if first.IsZero() || t.Before(first) {
			first = t
		}
		if t.After(last) {
			last = t
		}
	}
	if first.IsZero() {
		a.gap(reach.GapUnavailable)
		return nil
	}
	if !a.inWindow(first) || !a.inWindow(last) {
		if !last.Before(a.scope.WindowStart) && first.Before(a.scope.WindowEnd) {
			a.gap(reach.GapUnavailable)
		}
		return nil
	}
	record := a.record("event", e.Metadata.UID, first, last)
	record.Container = container
	record.Data = native
	return a.put(record)
}

type containerStatus struct {
	Name, Image, ImageID, ContainerID string
	RestartCount                      int64
	State                             struct {
		Running *struct{ StartedAt time.Time }
	}
}

type podSnapshot struct {
	meta      objectMeta
	container containerStatus
}

func (a *acquisition) pod() (podSnapshot, error) {
	data, err := a.get(apiRead{method: http.MethodGet, namespace: a.reg.Namespace, resource: "pods", name: a.reg.Pod})
	if err != nil {
		return podSnapshot{}, err
	}
	var p struct {
		Kind, APIVersion string
		Metadata         objectMeta
		Spec             struct {
			Containers []struct{ Name, Image string }
		}
		Status struct{ ContainerStatuses []containerStatus }
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return podSnapshot{}, errQuery
	}
	if p.Kind != "Pod" || p.APIVersion != "v1" || p.Metadata.UID != a.reg.PodUID ||
		p.Metadata.Name != a.reg.Pod || p.Metadata.Namespace != a.reg.Namespace || p.Metadata.ResourceVersion == "" {
		return podSnapshot{}, errIdentity
	}
	for _, c := range p.Spec.Containers {
		if c.Name != a.reg.Container {
			continue
		}
		for _, status := range p.Status.ContainerStatuses {
			if status.Name == c.Name {
				if status.Image == "" {
					status.Image = c.Image
				}
				return podSnapshot{p.Metadata, status}, nil
			}
		}
		return podSnapshot{p.Metadata, containerStatus{Name: c.Name, Image: c.Image}}, nil
	}
	return podSnapshot{}, errIdentity
}

func (r *evidenceRecord) identify(c containerStatus) {
	r.Container, r.Image, r.ImageID, r.ContainerID = c.Name, c.Image, c.ImageID, c.ContainerID
}

func stableContainer(before, after containerStatus) bool {
	return before.Name == after.Name && before.Image == after.Image && before.ImageID == after.ImageID &&
		before.ContainerID != "" && before.ContainerID == after.ContainerID && before.RestartCount == after.RestartCount &&
		before.State.Running != nil && after.State.Running != nil &&
		before.State.Running.StartedAt.Equal(after.State.Running.StartedAt)
}

func (a *acquisition) workload() error {
	before, err := a.pod()
	if err != nil {
		return err
	}
	c := before.container
	observedAt := time.Now().UTC()
	if a.inWindow(observedAt) {
		record := a.record("pod-metadata", a.reg.PodUID, observedAt, observedAt)
		record.identify(c)
		if !before.meta.CreationTimestamp.IsZero() {
			record.PodCreatedAt = &before.meta.CreationTimestamp
		}
		if err := a.put(record); err != nil {
			return err
		}
	} else {
		a.gap(reach.GapUnavailable)
	}
	if c.State.Running == nil || c.ContainerID == "" {
		return errUnavailable
	}
	if a.scope.WindowStart.Nanosecond() != 0 {
		a.gap(reach.GapTruncated)
	}
	if c.RestartCount > 0 || c.State.Running.StartedAt.After(a.scope.WindowStart) {
		a.gap(reach.GapRetention)
	}
	log, err := a.get(apiRead{method: http.MethodGet, namespace: a.reg.Namespace, resource: "pods",
		name: a.reg.Pod, subresource: "log", container: a.reg.Container})
	if err != nil {
		return err
	}
	after, err := a.pod()
	if err != nil {
		return err
	}
	if !stableContainer(c, after.container) {
		return errIdentity
	}
	return a.logs(log, c)
}

func (a *acquisition) logs(native []byte, c containerStatus) error {
	if int64(len(native)) >= a.logLimit() {
		a.gap(reach.GapTruncated)
	}
	var accepted bytes.Buffer
	var first, last time.Time
	for len(native) > 0 {
		line, remaining, complete := bytes.Cut(native, []byte{'\n'})
		if !complete {
			a.gap(reach.GapTruncated)
			break
		}
		native = remaining
		stamp, _, found := bytes.Cut(line, []byte{' '})
		t, err := time.Parse(time.RFC3339Nano, string(stamp))
		if !found || err != nil {
			a.gap(reach.GapUnavailable)
			continue
		}
		if !a.inWindow(t) {
			continue
		}
		if first.IsZero() || t.Before(first) {
			first = t
		}
		if t.After(last) {
			last = t
		}
		accepted.Write(line)
		accepted.WriteByte('\n')
	}
	if first.IsZero() {
		a.gap(reach.GapUnavailable)
		return nil
	}
	record := a.record("pod-log", a.reg.PodUID, first, last)
	record.identify(c)
	record.Data = accepted.Bytes()
	return a.put(record)
}
