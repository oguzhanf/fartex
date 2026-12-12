package fake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// Router is a fake provider that serves a script to each run. A run is told apart
// by the text of the first user message of its conversation: the agent loop puts
// the id of its run there, and the first message does not change for the length of
// the run. Each run has its own cursor, so two runs of one script, or runs of
// different scripts, do not disturb each other.
//
// Amendment 4 of the plan names a script in the request's metadata. TurnRequest has
// no metadata field yet, and the gateway rejects fields it does not know, so the
// router selects by the text of the first user message instead. The router is for
// tests and for the exit check. Nothing outside this package names it.
type Router struct {
	// UniqueCallIDs makes the ids of tool calls differ from turn to turn of a script
	// (a repeating step would otherwise repeat its id, and the gateway refuses a
	// repeated id). It is off by default, so a script plays exactly as written.
	UniqueCallIDs bool

	mu       sync.Mutex
	scripts  map[string]namedScript
	rules    []rule
	fallback string
	runs     map[string]*runState
	requests []gateway.TurnRequest
	secret   string
	identity *gateway.ProviderIdentity
}

var (
	_ gateway.Provider     = (*Router)(nil)
	_ gateway.SecretHolder = (*Router)(nil)
)

// ScriptFunc is a script written in Go. call is 0 for the first turn of the run.
type ScriptFunc func(call int, req gateway.TurnRequest) (gateway.TurnResult, error)

type namedScript struct {
	steps []step
	fn    ScriptFunc
}

type rule struct{ match, script string }

type runState struct {
	script   namedScript
	provider *Provider
	calls    int
}

func NewRouter() *Router {
	return &Router{scripts: map[string]namedScript{}, runs: map[string]*runState{}}
}

// AddScript adds a script of steps, in the format of Load, under a name.
func (r *Router) AddScript(name string, reader io.Reader) error {
	provider, err := New(reader)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scripts[name] = namedScript{steps: provider.steps}
	return nil
}

// AddScriptFile adds a script from a file.
func (r *Router) AddScriptFile(name, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return errors.New("The gateway script could not be opened.")
	}
	defer file.Close()
	return r.AddScript(name, file)
}

// AddFunc adds a script written in Go under a name.
func (r *Router) AddFunc(name string, fn ScriptFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scripts[name] = namedScript{fn: fn}
}

// Assign makes the runs whose first user message contains match play the script.
// The first rule that matches wins.
func (r *Router) Assign(match, script string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rules = append(r.rules, rule{match: match, script: script})
}

// SetDefault names the script of a run that no rule matches.
func (r *Router) SetDefault(script string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fallback = script
}

// SetSecret sets the text that {{secret}} stands for in an echo step. The router
// also reports it from Secrets, so the gateway knows it as a secret to redact.
func (r *Router) SetSecret(secret string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.secret = secret
}

func (r *Router) Secrets() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.secret == "" {
		return nil
	}
	return []string{r.secret}
}

// Requests returns every request the router has served, in order.
func (r *Router) Requests() []gateway.TurnRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]gateway.TurnRequest(nil), r.requests...)
}

func (*Router) Name() string { return "fake" }

func (*Router) Probe(ctx context.Context) error { return ctx.Err() }

func firstUserText(req gateway.TurnRequest) (string, bool) {
	for _, message := range req.Messages {
		if message.Role != gateway.RoleUser {
			continue
		}
		var text strings.Builder
		for _, block := range message.Blocks {
			if block.Kind == gateway.BlockText {
				text.WriteString(block.Text)
			}
		}
		return text.String(), true
	}
	return "", false
}

func (r *Router) GenerateTurn(ctx context.Context, req gateway.TurnRequest) (gateway.TurnResult, error) {
	if err := ctx.Err(); err != nil {
		return gateway.TurnResult{}, err
	}
	text, ok := firstUserText(req)
	if !ok {
		return gateway.TurnResult{}, gateway.ErrBadRequest{Message: "The fake provider found no user message to tell the run by."}
	}
	sum := sha256.Sum256([]byte(text))
	key := hex.EncodeToString(sum[:])

	r.mu.Lock()
	r.requests = append(r.requests, req)
	state := r.runs[key]
	if state == nil {
		name := r.fallback
		for _, rl := range r.rules {
			if strings.Contains(text, rl.match) {
				name = rl.script
				break
			}
		}
		script, found := r.scripts[name]
		if !found {
			r.mu.Unlock()
			return gateway.TurnResult{}, gateway.ErrBadRequest{Message: "The fake provider has no script for this run."}
		}
		state = &runState{script: script}
		if script.fn == nil {
			state.provider = &Provider{steps: script.steps}
		}
		r.runs[key] = state
	}
	call := state.calls
	state.calls++
	secret := r.secret
	unique := r.UniqueCallIDs
	r.mu.Unlock()

	var (
		result gateway.TurnResult
		err    error
	)
	if state.script.fn != nil {
		result, err = state.script.fn(call, req)
	} else {
		result, err = state.provider.GenerateTurn(ctx, req)
	}
	if err != nil {
		return gateway.TurnResult{}, err
	}
	result.Blocks = append([]gateway.Block(nil), result.Blocks...)
	for i := range result.Blocks {
		block := &result.Blocks[i]
		block.Text = strings.ReplaceAll(block.Text, "{{secret}}", secret)
		if unique && block.Kind == gateway.BlockToolUse {
			block.ID += "-" + strconv.Itoa(call)
		}
	}
	return result, nil
}
