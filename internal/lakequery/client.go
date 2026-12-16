package lakequery

import (
	"context"
	"errors"

	"github.com/oguzhanf/fartex/internal/analysis"
)

var (
	ErrForbidden   = errors.New("query_forbidden")
	ErrQuery       = analysis.ErrInvalidQuery
	ErrStaleCursor = errors.New("stale_cursor")
	ErrSegment     = errors.New("segment_refused")
	ErrLimit       = analysis.ErrQueryLimit
	ErrCapacity    = errors.New("query_capacity")
	ErrUnavailable = analysis.ErrQueryUnavailable
)

type Client struct{ Broker *Broker }

func (c *Client) Search(ctx context.Context, snap analysis.Snapshot, q analysis.Query) (analysis.QueryPage, error) {
	if c == nil || c.Broker == nil {
		return analysis.QueryPage{}, ErrUnavailable
	}
	return c.Broker.search(ctx, snap, q, true)
}

func (c *Client) GetEvent(ctx context.Context, snap analysis.Snapshot, eventID string) (analysis.Event, error) {
	if !validEventID(eventID) {
		return analysis.Event{}, ErrQuery
	}
	if c == nil || c.Broker == nil {
		return analysis.Event{}, ErrUnavailable
	}
	page, err := c.Broker.search(ctx, snap, analysis.Query{
		IncludeUnknown: true, EqualField: "event_id", EqualValue: eventID, Limit: 1,
	}, false)
	if err != nil {
		return analysis.Event{}, err
	}
	if len(page.Events) != 1 {
		return analysis.Event{}, ErrForbidden
	}
	return page.Events[0], nil
}
