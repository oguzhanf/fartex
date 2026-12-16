package search

import (
	"reflect"
	"testing"
)

func TestM8ClusterQueryScopeAndReplay(t *testing.T) {
	got := checkIndex(t, func(current func() QueryScope) fixtureSearch { return &ClickHouse{Current: current} })
	want := checkIndex(t, func(current func() QueryScope) fixtureSearch { return &OpenSearch{Current: current} })
	if !reflect.DeepEqual(got, want) {
		t.Fatal("query parity")
	}
}
