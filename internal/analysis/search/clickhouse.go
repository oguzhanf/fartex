package search

import (
	"context"

	"github.com/oguzhanf/fartex/internal/analysis"
)

// ClickHouse exercises the same in-memory reference contract as OpenSearch.
// No SQL or provider-level parity is implied.
type ClickHouse struct {
	Current func() QueryScope
	index   fixtureIndex
}

func (s *ClickHouse) Rebuild(ctx context.Context, scope QueryScope, rows []analysis.Event) error {
	return s.index.rebuild(ctx, s.Current, scope, rows)
}

func (s *ClickHouse) Query(ctx context.Context, scope QueryScope, q Query) (Result, error) {
	return s.index.query(ctx, s.Current, scope, q)
}
