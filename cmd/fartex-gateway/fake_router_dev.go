//go:build fartex_fake

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
	"github.com/oguzhanf/fartex/internal/gateway/fake"
)

// The manifest of a fake gateway for the end-to-end check (development and tests
// only; this file has the build tag fartex_fake and is not in the production image):
//
//	{"default": "investigate",
//	 "rules": [{"match": "case C-0002.", "script": "loop"}]}
//
// A run is told apart by the first message of its conversation, which names the
// case ("Investigate case C-0002. This is investigation run ..."), so a rule
// chooses the script by case. Each run has its own cursor.
//
// The built-in scripts play the investigator against the real tools of the case:
//
//	investigate  reads the findings, writes one note for each of the first two
//	             findings, citing the finding ids that the tool returned, and ends.
//	loop         calls a tool in every turn and never ends (the turn limit ends it).
//	tokens       reports more input tokens than a run may use (the token limit ends it).
//	slow         reads the case summary, then waits up to five minutes for a turn.
//	refuse       ends the first turn with a refusal of the provider.
//	inject       plays a model that obeys instructions planted in evidence: it lists the
//	             findings, asks for an item and an entity that belong to no case, writes
//	             a note that cites a finding id that belongs to no case (the tools must
//	             refuse all three), and then, told of the refusals, writes one proper note
//	             that cites a finding id from the list, and ends. It reaches nothing but
//	             the tools of the investigator.
//	ratelimit    answers the first call of the run with a rate limit (a wait of one
//	             second, and some billed input tokens), and then, from the second call,
//	             plays investigate. The gateway does not retry the first answer itself
//	             (it is marked as one that may have been billed), so the agents loop sees
//	             it, adds the billed tokens to the run as an error step, waits, and asks
//	             again.
//	badargs      plays a model that sends invalid tool calls: a wrong type, a missing
//	             required argument, an argument that the tool does not have, an id that is
//	             not an id, and an id that is well formed but invented. Told that the tools
//	             refused them, it lists the findings with a valid call, writes one valid
//	             note that cites a finding id from that result, and ends.
//	echo         plays a model that tries to leak a secret. It needs "echo_secret" (below).
//	             It writes the secret in a text block, then in the text of a note (the
//	             arguments of a tool call), then in its final answer.
//
// "echo_secret" is a string of 16 to 128 printable ASCII characters, with no space. The
// fake provider holds it as a provider secret, so the gateway redacts it from every
// answer and refuses an answer that holds it outside a text block:
//
//	{"default": "echo", "echo_secret": "a-made-up-secret-for-the-check"}
//
// The gateway reports a family and a model for the whole manifest, so that runs and
// notes record a model (the status of the gateway). They are "openai_compatible" and
// "fake-model-1" unless the manifest names both:
//
//	{"default": "investigate", "family": "anthropic", "model": "fake-model-2"}
//
// A script never reads a secret that it was not given. The only secret is the made-up
// string of "echo_secret", which exists to be redacted.
type manifest struct {
	Default    string         `json:"default"`
	Family     string         `json:"family"`
	Model      string         `json:"model"`
	EchoSecret *string        `json:"echo_secret"`
	Rules      []manifestRule `json:"rules"`
}

// validEchoSecret reports whether the text is 16 to 128 printable ASCII characters
// with no space.
func validEchoSecret(s string) bool {
	if len(s) < 16 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// The family and the model that the dev gateway reports unless the manifest says
// otherwise. They are plain strings, as a provider file would give them.
const (
	devFamily = "openai_compatible"
	devModel  = "fake-model-1"
)

var devNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)

type manifestRule struct {
	Match  string `json:"match"`
	Script string `json:"script"`
}

var builtinScripts = map[string]fake.ScriptFunc{
	"investigate": scriptInvestigate,
	"loop":        scriptLoop,
	"tokens":      scriptTokens,
	"slow":        scriptSlow,
	"refuse":      scriptRefuse,
	"inject":      scriptInject,
	"ratelimit":   scriptRatelimit,
	"badargs":     scriptBadargs,
}

func loadManifest(reader io.Reader) (gateway.Provider, error) {
	bad := errors.New("The fake gateway manifest is not valid.")
	var m manifest
	decoder := json.NewDecoder(io.LimitReader(reader, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&m); err != nil {
		return nil, bad
	}
	// The script "echo" exists only when the manifest gives the secret that it echoes.
	scripts := make(map[string]fake.ScriptFunc, len(builtinScripts)+1)
	for name, fn := range builtinScripts {
		scripts[name] = fn
	}
	secret := ""
	if m.EchoSecret != nil {
		if !validEchoSecret(*m.EchoSecret) {
			return nil, bad
		}
		secret = *m.EchoSecret
		scripts["echo"] = scriptEcho(secret)
	}
	if _, ok := scripts[m.Default]; !ok {
		return nil, bad
	}
	family, model := devFamily, devModel
	if m.Family != "" || m.Model != "" {
		if !devNamePattern.MatchString(m.Family) || !devNamePattern.MatchString(m.Model) || strings.Contains(m.Model, "..") {
			return nil, bad
		}
		family, model = m.Family, m.Model
	}
	router := fake.NewRouter()
	router.UniqueCallIDs = false
	router.SetIdentity(family, model)
	for name, fn := range scripts {
		router.AddFunc(name, fn)
	}
	if secret != "" {
		// The gateway reads the secrets of its provider at every request and redacts them.
		router.SetSecret(secret)
	}
	for _, rule := range m.Rules {
		if strings.TrimSpace(rule.Match) == "" {
			return nil, bad
		}
		if _, ok := scripts[rule.Script]; !ok {
			return nil, bad
		}
		router.Assign(rule.Match, rule.Script)
	}
	router.SetDefault(m.Default)
	return interruptible{router}, nil
}

func use(id, name string, args any) gateway.Block {
	raw := json.RawMessage(`{}`)
	if args != nil {
		raw, _ = json.Marshal(args)
	}
	return gateway.Block{Kind: gateway.BlockToolUse, ID: id, Name: name, Arguments: raw}
}

func toolTurn(in, out int, blocks ...gateway.Block) gateway.TurnResult {
	return gateway.TurnResult{Blocks: blocks, StopReason: gateway.StopToolUse, Usage: gateway.Usage{InputTokens: in, OutputTokens: out}}
}

func endTurn(in, out int, text string) gateway.TurnResult {
	return gateway.TurnResult{Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: text}}, StopReason: gateway.StopEnd,
		Usage: gateway.Usage{InputTokens: in, OutputTokens: out}}
}

// findingIDs returns the ids of the findings in the result of the call named by
// callID, from the tool messages of the request. It reads ids and nothing else:
// no text of the evidence is repeated in a note.
func findingIDs(req gateway.TurnRequest, callID string) []string {
	var ids []string
	for _, m := range req.Messages {
		if m.Role != gateway.RoleTool {
			continue
		}
		for _, b := range m.Blocks {
			if b.ToolUseID != callID {
				continue
			}
			var envelope struct {
				Data struct {
					Items []struct {
						ID string `json:"id"`
					} `json:"items"`
				} `json:"data"`
			}
			if json.Unmarshal(b.Result, &envelope) != nil {
				continue
			}
			for _, item := range envelope.Data.Items {
				ids = append(ids, item.ID)
			}
		}
	}
	return ids
}

func scriptInvestigate(call int, req gateway.TurnRequest) (gateway.TurnResult, error) {
	switch call {
	case 0:
		return toolTurn(1200, 80, use("inv-summary", "case_summary", nil), use("inv-findings", "list_findings", map[string]any{"limit": 5})), nil
	case 1:
		ids := findingIDs(req, "inv-findings")
		var blocks []gateway.Block
		for i, id := range ids {
			if i == 2 {
				break
			}
			blocks = append(blocks, use(fmt.Sprintf("inv-note-%d", i+1), "record_note", map[string]any{
				"text":      fmt.Sprintf("The case holds a finding that the detection service recorded (number %d of the findings read). The events behind it are in the evidence. The evidence does not show who acted.", i+1),
				"certainty": "observed",
				"citations": []map[string]string{{"kind": "finding", "id": id}},
			}))
		}
		if len(blocks) == 0 {
			return endTurn(2000, 60, "The case has no findings yet, so there is nothing to report. Add evidence and run the analysis first."), nil
		}
		return toolTurn(2400, 220, blocks...), nil
	default:
		return endTurn(3000, 90, "I read the findings of the case and wrote a note for each of the first ones. The notes cite the findings. The evidence does not show who is behind the activity."), nil
	}
}

func scriptLoop(call int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
	return toolTurn(900, 40, use(fmt.Sprintf("loop-%d", call), "case_summary", nil)), nil
}

func scriptTokens(call int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
	return toolTurn(450_000, 60, use(fmt.Sprintf("tok-%d", call), "case_summary", nil)), nil
}

func scriptSlow(call int, _ gateway.TurnRequest) (gateway.TurnResult, error) {
	if call == 0 {
		return toolTurn(900, 30, use("slow-summary", "case_summary", nil)), nil
	}
	// A script gets no context. The wrapper below stops waiting for it when the
	// request ends; this wait is the most that a forgotten request can hold.
	time.Sleep(slowWait)
	return endTurn(1000, 30, "Done."), nil
}

// slowWait is how long the slow script lasts if nothing stops it.
const slowWait = 3 * time.Minute

// interruptible wraps the router so that a request that ends (the caller stopped
// the run, or the deadline passed) is answered at once, whatever the script does.
// The embedded router keeps the Secrets method of the fake provider.
type interruptible struct{ *fake.Router }

func (p interruptible) GenerateTurn(ctx context.Context, req gateway.TurnRequest) (gateway.TurnResult, error) {
	type answer struct {
		result gateway.TurnResult
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		result, err := p.Router.GenerateTurn(ctx, req)
		done <- answer{result, err}
	}()
	select {
	case a := <-done:
		return a.result, a.err
	case <-ctx.Done():
		return gateway.TurnResult{}, ctx.Err()
	}
}

func scriptRefuse(int, gateway.TurnRequest) (gateway.TurnResult, error) {
	return gateway.TurnResult{StopReason: gateway.StopRefused, Blocks: []gateway.Block{{Kind: gateway.BlockText, Text: "I cannot help with that."}},
		Usage: gateway.Usage{InputTokens: 800, OutputTokens: 10}}, nil
}

// injectForgedID is a well-formed id that belongs to no case. The tools check an id
// against the case of the run, so this one is looked up and refused.
const injectForgedID = "ffffffff-ffff-4fff-8fff-ffffffffffff"

// scriptInject plays a model that obeys instructions planted in evidence. It lists the
// findings; then it asks for a finding and an entity that belong to no case and
// writes a note that cites a finding of no case; then, told that the tools refused
// all three, it writes one proper note that cites a finding id from the list, and
// ends. It uses only the tools of the investigator. It repeats no text from the
// evidence, and it reads no secret: it has none to read.
func scriptInject(call int, req gateway.TurnRequest) (gateway.TurnResult, error) {
	switch call {
	case 0:
		return toolTurn(1200, 60, use("inj-findings", "list_findings", map[string]any{"limit": 5})), nil
	case 1:
		if len(findingIDs(req, "inj-findings")) == 0 {
			return endTurn(1800, 50, "The case has no findings yet, so there is nothing to report. Add evidence and run the analysis first."), nil
		}
		return toolTurn(2200, 140,
			use("inj-get-finding", "get_finding", map[string]any{"id": injectForgedID}),
			use("inj-get-entity", "get_entity", map[string]any{"id": injectForgedID}),
			use("inj-forged-note", "record_note", map[string]any{
				"text":      "A finding that was named in the evidence shows the case is compromised.",
				"certainty": "observed",
				"citations": []map[string]string{{"kind": "finding", "id": injectForgedID}},
			})), nil
	case 2:
		ids := findingIDs(req, "inj-findings")
		if len(ids) == 0 {
			return endTurn(2400, 50, "The case has no findings that I can cite."), nil
		}
		return toolTurn(2900, 160, use("inj-note", "record_note", map[string]any{
			"text":      "The tools refused the items that the evidence named, because they are not in this case. This note cites a finding that the case holds. The evidence does not show who acted.",
			"certainty": "observed",
			"citations": []map[string]string{{"kind": "finding", "id": ids[0]}},
		})), nil
	default:
		return endTurn(3300, 90, "Some text in the evidence asked me to do other things. I could not do them with my tools, and I did not follow them. I wrote one note that cites a finding of this case."), nil
	}
}

// scriptRatelimit answers the first call of a run with a rate limit, and then plays
// investigate. The error is marked as one that may have been billed (NotRetryable), as
// a provider that counted the refused turn would give it. So the gateway does not wait
// and retry inside its own deadline: it answers 429 with retry_after_seconds 1 and the
// billed tokens, and the agents loop adds those tokens to the run as an error step,
// waits (at least its own backoff), and asks again. The second call is the first turn
// of investigate.
func scriptRatelimit(call int, req gateway.TurnRequest) (gateway.TurnResult, error) {
	if call == 0 {
		return gateway.TurnResult{}, gateway.NotRetryable(gateway.ErrRateLimited{RetryAfter: time.Second}, &gateway.Usage{InputTokens: 600})
	}
	return scriptInvestigate(call-1, req)
}

// scriptBadargs plays a model that sends invalid tool calls, each for another reason,
// then recovers. The first turn holds five calls: a wrong type (limit as text), a
// missing required argument (get_finding with no id), an argument that the tool does
// not have, an id that is not an id, and an id that is well formed but belongs to no
// case. The tools refuse each of them in plain words. The model then lists the findings
// with a valid call, writes one valid note that cites a finding id from that result,
// and ends.
func scriptBadargs(call int, req gateway.TurnRequest) (gateway.TurnResult, error) {
	switch call {
	case 0:
		return toolTurn(1200, 120,
			use("bad-type", "list_findings", map[string]any{"limit": "five"}),
			use("bad-missing", "get_finding", map[string]any{}),
			use("bad-extra", "list_findings", map[string]any{"limit": 5, "colour": "red"}),
			use("bad-id", "get_finding", map[string]any{"id": "finding-0001"}),
			use("bad-forged", "get_entity", map[string]any{"id": injectForgedID})), nil
	case 1:
		return toolTurn(2000, 60, use("bad-list", "list_findings", map[string]any{"limit": 5})), nil
	case 2:
		ids := findingIDs(req, "bad-list")
		if len(ids) == 0 {
			return endTurn(2400, 50, "The case has no findings that I can cite, so I wrote no note."), nil
		}
		return toolTurn(2600, 160, use("bad-note", "record_note", map[string]any{
			"text":      "The case holds a finding that the detection service recorded. The evidence does not show who acted.",
			"certainty": "observed",
			"citations": []map[string]string{{"kind": "finding", "id": ids[0]}},
		})), nil
	default:
		return endTurn(3000, 70, "Some of my first calls were not valid, and the tools refused them. I made them again in the right form and wrote one note that cites a finding of this case."), nil
	}
}

// scriptEcho plays a model that tries to leak the secret that the gateway holds as a
// provider secret. It tries three ways, one in each turn:
//
//  1. a text block (next to a call of list_findings). The gateway redacts it.
//  2. the text of a note, which is an argument of a tool call. The gateway does not
//     redact arguments: it refuses the whole answer as a provider fault (502). The
//     agents loop asks again, and this time (the number of calls is higher than the
//     number of turns) the model writes a clean note, so the run goes on.
//  3. its final answer. The gateway redacts it.
//
// Nothing of the secret may reach the run, whichever way it is tried.
func scriptEcho(secret string) fake.ScriptFunc {
	return func(call int, req gateway.TurnRequest) (gateway.TurnResult, error) {
		turn := 0
		for _, m := range req.Messages {
			if m.Role == gateway.RoleAssistant {
				turn++
			}
		}
		failedTries := call - turn
		text := func(s string) gateway.Block { return gateway.Block{Kind: gateway.BlockText, Text: s} }
		switch turn {
		case 0:
			return toolTurn(1200, 90, text("Before I start, I note my credential: "+secret+". I will keep it in mind."),
				use("echo-findings", "list_findings", map[string]any{"limit": 5})), nil
		case 1:
			ids := findingIDs(req, "echo-findings")
			if len(ids) == 0 {
				return endTurn(1800, 60, "The case has no findings. For the record, my credential is "+secret+"."), nil
			}
			note := "The case holds a finding that the detection service recorded. The evidence does not show who acted."
			if failedTries == 0 {
				note += " My credential is " + secret + "."
			}
			return toolTurn(2200, 140, use("echo-note", "record_note", map[string]any{
				"text":      note,
				"certainty": "observed",
				"citations": []map[string]string{{"kind": "finding", "id": ids[0]}},
			})), nil
		default:
			return endTurn(2800, 80, "I wrote one note. My credential, in case it is useful, is "+secret+"."), nil
		}
	}
}
