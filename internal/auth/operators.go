package auth

import (
	"context"
	"errors"
	"time"
)

var (
	ErrOperatorUnavailable = errors.New("operator is missing or disabled")
	ErrOperatorExists      = errors.New("operator name already exists")
)

// OperatorStore is used by the local Kit owner command. Operators created
// over this path receive a bound one-time link in the same transaction.
type OperatorStore interface {
	CreateOperator(context.Context, Operator, []byte, time.Time, time.Time) (Operator, error)
	CreateOperatorLink(context.Context, string, []byte, time.Time, time.Time) error
	ListOperators(context.Context) ([]Operator, error)
	DisableOperator(context.Context, string, time.Time) error
}

type OperatorService struct {
	Store OperatorStore
}

func (s *OperatorService) AddOperator(ctx context.Context, name string, investigator, approver, admin bool) (Operator, string, error) {
	token, err := NewToken()
	if err != nil {
		return Operator{}, "", err
	}
	now := time.Now().UTC()
	op, err := s.Store.CreateOperator(ctx, Operator{Name: name, Investigator: investigator, Approver: approver, Admin: admin}, HashToken(token), now, now.Add(LinkTTL))
	if err != nil {
		return Operator{}, "", err
	}
	return op, token, nil
}

func (s *OperatorService) NewOperatorLink(ctx context.Context, id string) (string, error) {
	token, err := NewToken()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	if err := s.Store.CreateOperatorLink(ctx, id, HashToken(token), now, now.Add(LinkTTL)); err != nil {
		return "", err
	}
	return token, nil
}

func (s *OperatorService) ListOperators(ctx context.Context) ([]Operator, error) {
	return s.Store.ListOperators(ctx)
}

func (s *OperatorService) DisableOperator(ctx context.Context, id string) error {
	return s.Store.DisableOperator(ctx, id, time.Now().UTC())
}
