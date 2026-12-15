package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
)

// AgentRole selects a server assignment, independently of message authorship.
type AgentRole string

const (
	AgentRoleLead           AgentRole = "lead"
	AgentRoleAnalysis       AgentRole = "analysis"
	AgentRoleBulkExtraction AgentRole = "bulk_extraction"
)

func (role AgentRole) valid() bool {
	return role == AgentRoleLead || role == AgentRoleAnalysis || role == AgentRoleBulkExtraction
}

type RouteCapabilities struct {
	Tools, StrictTools, StructuredOutputs, Streaming bool
	TokenBoundMode, OutputTokenField                 string
	RefusalSignaling                                 bool
}

// Route is deployment metadata. CredentialRef identifies a server-side
// configuration entry and is never part of the provider request.
type Route struct {
	ID, Provider, Model, EndpointFingerprint         string
	PolicyRevision, RetentionRevision, SuiteRevision string
	CredentialRef                                    string `json:"-"`
	Capabilities                                     RouteCapabilities
	AllowedEfforts                                   []Effort
}

type RoleRoutes struct {
	Primary Route
	Second  *Route
}

// The zero value is offline. No live role policy has been approved.
type RoleConfig struct {
	Roles       map[AgentRole]RoleRoutes
	fixtureOnly bool
}

func NewFixtureRoleConfig(roles map[AgentRole]RoleRoutes) (RoleConfig, error) {
	c := RoleConfig{Roles: roles, fixtureOnly: true}
	if err := c.Validate(); err != nil {
		return RoleConfig{}, err
	}
	return c, nil
}

func (c RoleConfig) Validate() error {
	if len(c.Roles) != 0 && !c.fixtureOnly {
		return errors.New("live role mappings disabled")
	}
	byID := make(map[string]Route)
	check := func(route Route) error {
		if prev, ok := byID[route.ID]; ok && !reflect.DeepEqual(prev, route) {
			return errors.New("conflicting metadata for route ID")
		}
		byID[route.ID] = route
		return route.validateFixture()
	}
	for role, pair := range c.Roles {
		if !role.valid() {
			return errors.New("unknown agent role")
		}
		if err := check(pair.Primary); err != nil {
			return err
		}
		if pair.Second == nil {
			continue
		}
		if err := check(*pair.Second); err != nil {
			return err
		}
		if strings.EqualFold(pair.Primary.Provider, pair.Second.Provider) {
			return errors.New("fallback requires a distinct provider")
		}
		if pair.Primary.ID == pair.Second.ID || pair.Primary.EndpointFingerprint == pair.Second.EndpointFingerprint {
			return errors.New("fallback reuses route identity")
		}
	}
	return nil
}

func (r Route) validateFixture() error {
	if !runIDPattern.MatchString(r.ID) || !statusFamilyPattern.MatchString(r.Provider) ||
		!runIDPattern.MatchString(r.Model) || !fingerprintPattern.MatchString(r.EndpointFingerprint) ||
		!runIDPattern.MatchString(r.SuiteRevision) || r.CredentialRef != "" {
		return errors.New("invalid fixture route identity")
	}
	if r.PolicyRevision != "fixture-v1" || r.RetentionRevision != "fixture-v1" {
		return errors.New("unknown fixture policy or retention revision")
	}
	caps := r.Capabilities
	if caps.TokenBoundMode != "fixture" || (caps.StrictTools && !caps.Tools) ||
		(caps.OutputTokenField != "max_tokens" && caps.OutputTokenField != "max_completion_tokens") {
		return errors.New("invalid fixture capabilities")
	}
	if len(r.AllowedEfforts) == 0 {
		return errors.New("missing route efforts")
	}
	for _, effort := range r.AllowedEfforts {
		switch effort {
		case EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax:
		default:
			return errors.New("invalid route effort")
		}
	}
	return nil
}

// ValidateRequest checks a server-built adapter DTO. It grants no permission
// to dispatch and does not replace scoped tool or projection validation.
func (r Route) ValidateRequest(req TurnRequest) error {
	if err := r.validateFixture(); err != nil {
		return err
	}
	if !slices.Contains(r.AllowedEfforts, req.Effort) ||
		(len(req.Tools) > 0 && !r.Capabilities.Tools) ||
		(len(req.OutputSchema) > 0 && !r.Capabilities.StructuredOutputs) {
		return ErrBadRequest{Message: "Unsupported route feature."}
	}
	return req.validate(true)
}

type QualificationGate interface {
	AllowRole(ctx context.Context, role AgentRole, route Route) error
}

// RunReference comes from authenticated server state, never fixture input.
type RunReference struct {
	ActorID, RunID, CaseID string
	LeaseGeneration        int64
}

type RoutedTurn struct {
	Run        RunReference `json:"-"`
	Role       AgentRole    `json:"-"`
	TurnID     string       `json:"turn_id"`
	Projection ContextPage  `json:"projection"`
}

// FixtureTurn deliberately has no provider, callback or network capability.
func (c RoleConfig) FixtureTurn(run RunReference, role AgentRole, body []byte) (RoutedTurn, error) {
	_, mapped := c.Roles[role]
	if !c.fixtureOnly || !mapped || c.Validate() != nil || run.LeaseGeneration <= 0 ||
		!runIDPattern.MatchString(run.ActorID) || !runIDPattern.MatchString(run.RunID) ||
		!runIDPattern.MatchString(run.CaseID) || len(body) > MaxRequestBytes {
		return RoutedTurn{}, errors.New("invalid fixture assignment")
	}
	// The caller can request an empty fixture only. New projection fields
	// belong to the trusted reader, never to this input contract.
	var turn struct {
		TurnID     string `json:"turn_id"`
		Projection struct {
			Revision uint32 `json:"revision"`
		} `json:"projection"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&turn) != nil || dec.Decode(new(any)) != io.EOF ||
		!runIDPattern.MatchString(turn.TurnID) || turn.Projection.Revision != 1 {
		return RoutedTurn{}, errors.New("invalid fixture turn")
	}
	return RoutedTurn{Run: run, Role: role, TurnID: turn.TurnID, Projection: ContextPage{Revision: 1}}, nil
}
