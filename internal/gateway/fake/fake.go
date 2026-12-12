package fake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

type step struct {
	Result       *gateway.TurnResult `json:"result,omitempty"`
	Error        string              `json:"error,omitempty"`
	RetryAfterMS int64               `json:"retry_after_ms,omitempty"`
	SleepMS      int64               `json:"sleep_ms,omitempty"`
	Echo         *string             `json:"echo,omitempty"`
	Repeat       bool                `json:"repeat,omitempty"`
}

// Provider consumes one script step per call. A repeating final step can be
// called any number of times. Probe leaves the script position alone.
type Provider struct {
	mu       sync.Mutex
	steps    []step
	next     int
	identity *gateway.ProviderIdentity
}

var _ gateway.Provider = (*Provider)(nil)

func Load(path string) (*Provider, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("The gateway script could not be opened.")
	}
	defer file.Close()
	return New(file)
}

func New(reader io.Reader) (*Provider, error) {
	const maxScriptBytes = 4 << 20
	limited := &io.LimitedReader{R: reader, N: maxScriptBytes + 1}
	decoder := json.NewDecoder(limited)
	decoder.DisallowUnknownFields()
	var steps []step
	if err := decoder.Decode(&steps); err != nil {
		return nil, errors.New("The gateway script must contain a JSON list of steps.")
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF || limited.N == 0 {
		return nil, errors.New("The gateway script contains extra data or exceeds the size limit.")
	}
	if len(steps) == 0 {
		return nil, errors.New("The gateway script needs at least one step.")
	}
	for i, step := range steps {
		if !step.valid() || (step.Repeat && i != len(steps)-1) {
			return nil, fmt.Errorf("Gateway script step %d is invalid.", i+1)
		}
	}
	return &Provider{steps: steps}, nil
}

func (s step) valid() bool {
	const maxMilliseconds = int64(time.Duration(1<<63-1) / time.Millisecond)
	if s.SleepMS < 0 || s.SleepMS > maxMilliseconds || s.RetryAfterMS < 0 || s.RetryAfterMS > maxMilliseconds {
		return false
	}
	if s.RetryAfterMS != 0 && s.Error != "rate_limited" {
		return false
	}
	actions := 0
	if s.Result != nil {
		actions++
	}
	if s.Echo != nil {
		actions++
	}
	if s.SleepMS != 0 {
		actions++
	}
	switch s.Error {
	case "":
	case "auth", "rate_limited", "unavailable", "timeout", "bad_request", "refused":
		actions++
	default:
		return false
	}
	return actions == 1
}

func (*Provider) Name() string { return "fake" }

func (*Provider) Probe(ctx context.Context) error { return ctx.Err() }

func (p *Provider) GenerateTurn(ctx context.Context, _ gateway.TurnRequest) (gateway.TurnResult, error) {
	if err := ctx.Err(); err != nil {
		return gateway.TurnResult{}, err
	}
	s, ok := p.takeStep()
	if !ok {
		return gateway.TurnResult{}, gateway.ErrUnavailable{Message: "The gateway script has no remaining steps."}
	}
	switch {
	case s.Result != nil:
		return cloneResult(*s.Result), nil
	case s.Echo != nil:
		return gateway.TurnResult{
			Blocks:     []gateway.Block{{Kind: gateway.BlockText, Text: *s.Echo}},
			StopReason: gateway.StopEnd,
		}, nil
	case s.SleepMS != 0:
		timer := time.NewTimer(time.Duration(s.SleepMS) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return gateway.TurnResult{}, ctx.Err()
		case <-timer.C:
			return gateway.TurnResult{}, gateway.ErrTimeout{}
		}
	default:
		return gateway.TurnResult{}, s.providerError()
	}
}

func (p *Provider) takeStep() (step, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next == len(p.steps) {
		return step{}, false
	}
	s := p.steps[p.next]
	if !s.Repeat {
		p.next++
	}
	return s, true
}

func (s step) providerError() error {
	switch s.Error {
	case "auth":
		return gateway.ErrAuth{}
	case "rate_limited":
		return gateway.ErrRateLimited{RetryAfter: time.Duration(s.RetryAfterMS) * time.Millisecond}
	case "unavailable":
		return gateway.ErrUnavailable{}
	case "timeout":
		return gateway.ErrTimeout{}
	case "bad_request":
		return gateway.ErrBadRequest{}
	case "refused":
		return gateway.ErrRefused{}
	default:
		return gateway.ErrUnavailable{}
	}
}

func cloneResult(result gateway.TurnResult) gateway.TurnResult {
	result.Blocks = append([]gateway.Block(nil), result.Blocks...)
	for i := range result.Blocks {
		block := &result.Blocks[i]
		block.Arguments = append(json.RawMessage(nil), block.Arguments...)
		block.Result = append(json.RawMessage(nil), block.Result...)
		block.State = append(json.RawMessage(nil), block.State...)
	}
	return result
}
