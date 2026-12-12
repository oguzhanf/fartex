package gateway

import (
	"context"
	"sync"
	"testing"
)

type testProvider struct {
	name     string
	generate func(context.Context, TurnRequest) (TurnResult, error)
	probe    func(context.Context) error
}

func (p *testProvider) Name() string { return p.name }

func (p *testProvider) GenerateTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	return p.generate(ctx, req)
}

func (p *testProvider) Probe(ctx context.Context) error {
	if p.probe == nil {
		return ctx.Err()
	}
	return p.probe(ctx)
}

func TestRegistrySwapDuringCalls(t *testing.T) {
	makeProvider := func(name string) Provider {
		return &testProvider{name: name, generate: func(context.Context, TurnRequest) (TurnResult, error) {
			return TurnResult{ProviderRequestID: name}, nil
		}}
	}
	first, second := makeProvider("first"), makeProvider("second")
	var registry Registry
	if registry.Provider() != nil {
		t.Fatal("zero-value registry should be empty")
	}
	registry.Set(first)
	snapshot := registry.Provider()
	start := make(chan struct{})
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			<-start
			for range 500 {
				provider := registry.Provider()
				if provider == nil {
					continue
				}
				result, err := provider.GenerateTurn(context.Background(), TurnRequest{})
				if err != nil || result.ProviderRequestID != provider.Name() {
					t.Errorf("Provider %q returned %+v, %v", provider.Name(), result, err)
					return
				}
			}
		})
	}
	close(start)
	for range 500 {
		registry.Set(second)
		registry.Set(nil)
		registry.Set(first)
	}
	registry.Set(second)
	workers.Wait()
	if registry.Provider() != second || snapshot != first {
		t.Fatal("a replacement should affect future acquisitions only")
	}
}
