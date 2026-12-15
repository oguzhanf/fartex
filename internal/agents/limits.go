// Package agents is the read-only lead investigator of M1d. It runs one
// investigation of one case: it asks the model gateway for a turn, runs the tool
// calls itself against the ledger with the read-only investigator role, and writes
// every step to the ledger.
//
// Everything that comes from evidence is untrusted data. The model sees it only
// inside a fixed delimiter scheme (wrap.go), cut to a bound, and without control
// characters. The limits of a run are enforced by the loop, not by the model.
package agents

import (
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// The limits of one run. They are named so that tests, messages and documents agree.
const (
	MaxTurns        = 40
	MaxInputTokens  = 400_000
	MaxOutputTokens = 40_000
	MaxRunDuration  = 20 * time.Minute
	// MaxToolResultBytes is the size of one tool result as it goes to the model.
	MaxToolResultBytes = 64 << 10
	// MaxToolCallsPerTurn is how many tool calls of one turn run. The rest get an error.
	MaxToolCallsPerTurn = 8
	// MaxContextBytes is the size of the messages of one request. The gateway refuses
	// a request above 4 MiB, and one request must not be able to pass the input budget
	// alone: at BytesPerToken bytes for a token, 1 MiB is at most about 350,000 tokens,
	// below MaxInputTokens (the loop also counts the system text and the tools).
	// The loop keeps below it: the oldest tool results are replaced by a short mark, and a run that
	// cannot fit ends as stopped.
	MaxContextBytes = 1 << 20
	// BytesPerToken is how many bytes of a request are counted as one input token
	// when the loop estimates a request before it is sent, and when a provider
	// reports no usage. Text, code and JSON hold about 3 to 4 bytes a token, and
	// some text holds fewer, so 3 is on the safe side: the estimate is not low.
	BytesPerToken = 3
	// MaxToolTime is the longest a tool may run. A tool is also never waited for
	// past the deadline of the run.
	MaxToolTime = 60 * time.Second
	// MaxTurnOutputTokens is the most output one turn may ask for.
	MaxTurnOutputTokens = 8192
	// MaxGatewayAttempts is how many times one turn is tried when the gateway or the
	// provider is not available.
	MaxGatewayAttempts = 3
	// MaxRetryWait is the longest wait before a new attempt.
	MaxRetryWait = 60 * time.Second
	// MaxTurnTimeout is the longest wait for one turn.
	MaxTurnTimeout = 5 * time.Minute
)

// Limits holds the limits of a run. DefaultLimits has the named constants; a test
// makes them smaller.
type Limits struct {
	Turns           int
	InputTokens     int64
	OutputTokens    int64
	Duration        time.Duration
	ToolResultBytes int
	ToolCalls       int
	ContextBytes    int
	TurnOutput      int
}

// Provisional offline ceilings. Admission can further reduce or refuse them.
const (
	fixtureChildInput  = 20_000
	fixtureChildOutput = 4_000
	fixturePageSize    = 10
)

func DefaultLimits() Limits {
	return Limits{
		Turns: MaxTurns, InputTokens: MaxInputTokens, OutputTokens: MaxOutputTokens, Duration: MaxRunDuration,
		ToolResultBytes: MaxToolResultBytes, ToolCalls: MaxToolCallsPerTurn, ContextBytes: MaxContextBytes,
		TurnOutput: MaxTurnOutputTokens,
	}
}

// Stop reasons: the short codes that agent_runs.stop_reason holds.
const (
	ReasonFinished         = "finished"
	ReasonTurnLimit        = "turn_limit"
	ReasonInputTokenLimit  = "input_token_limit"
	ReasonOutputTokenLimit = "output_token_limit"
	ReasonTimeLimit        = "time_limit"
	ReasonContextLimit     = "context_limit"
	ReasonRefused          = "refused"
	ReasonFiltered         = "filtered"
	ReasonOperatorStop     = "operator_stop"
	ReasonInterrupted      = "interrupted"
	ReasonNoModel          = "no_model"
	ReasonAuth             = "auth"
	ReasonRateLimited      = "rate_limited"
	ReasonUnavailable      = "unavailable"
	ReasonTimeout          = "timeout"
	ReasonProviderError    = "provider_error"
	ReasonGatewayDown      = "gateway_down"
	ReasonBadRequest       = "bad_request"
	ReasonBadResponse      = "bad_response"
	ReasonInternal         = "internal"
	// ReasonModelChanged: a turn was answered by another model than the one the run began with.
	ReasonModelChanged = "model_changed"
)

// The messages an analyst reads. They hold no text from evidence and none from the model.
const (
	msgFinished         = "The investigation finished."
	msgFinishedNoNotes  = "The investigation finished, but the investigator wrote no note."
	msgTurnLimit        = "The investigation reached its limit of 40 turns and stopped. The notes written so far are kept."
	msgInputTokenLimit  = "The investigation reached its limit of 400,000 input tokens and stopped. The notes written so far are kept."
	msgOutputTokenLimit = "The investigation reached its limit of 40,000 output tokens and stopped. The notes written so far are kept."
	msgTimeLimit        = "The investigation reached its limit of 20 minutes and stopped. The notes written so far are kept."
	msgContextLimit     = "The investigation gathered more text than one request can hold and stopped. The notes written so far are kept."
	msgRefused          = "The model declined to continue with this case, so the investigation stopped. The notes written so far are kept."
	msgFiltered         = "The model provider's content filter stopped the answer, so the investigation stopped. The notes written so far are kept."
	msgOperatorStop     = "An operator stopped the investigation. The notes written so far are kept."
	msgInterrupted      = "The investigation service stopped while this investigation was running, so it was ended. The notes written so far are kept. Start a new investigation."
	msgModelChanged     = "The model behind the gateway changed while this investigation ran, so it was stopped. The notes written so far are kept. Start a new investigation to use the new model."
	msgNoModel          = "No model is connected. Connect a model with the launcher (fartex model set), then start the investigation again."
	msgAuth             = "The model provider did not accept the credentials of the connected model, or the investigator is not allowed to use the model gateway. Check the model with the launcher (fartex model status)."
	msgRateLimited      = "The model provider is limiting requests. The investigation stopped after it tried again. Try again later."
	msgUnavailable      = "The model provider is not available. The investigation stopped after it tried again. Try again later."
	msgTimeout          = "The model provider did not answer in time. The investigation stopped after it tried again. Try again later."
	msgProviderError    = "The model provider returned an answer that could not be used. The investigation stopped after it tried again."
	msgGatewayDown      = "The investigation service could not reach the model gateway. The investigation stopped after it tried again. Check that the gateway is running."
	msgBadRequest       = "The model gateway did not accept the request of the investigation. This is a fault in Fartex, not in the case. The investigation stopped."
	msgBadResponse      = "The model asked for tools but named none, so its answer could not be used. The investigation stopped."
	msgInternal         = "The investigation stopped because of a fault in Fartex. The notes written so far are kept."
)

// EstimateRequestTokens is a cautious count of the input tokens of a request: the
// bytes of the request as the gateway client sends it, at BytesPerToken bytes a
// token, rounded up. The loop uses it before every call, and counts it when the
// provider reports no usage.
func EstimateRequestTokens(req gateway.TurnRequest) int64 {
	data, err := encodeJSON(req)
	if err != nil {
		// A request that cannot be encoded cannot be sent. Count it as the largest.
		return MaxInputTokens + 1
	}
	return estimateBytes(len(data))
}

func estimateBytes(n int) int64 { return (int64(n) + BytesPerToken - 1) / BytesPerToken }

// estimateBlocksTokens counts the tokens of an answer in the same cautious way.
func estimateBlocksTokens(blocks []gateway.Block) int64 {
	data, err := encodeJSON(blocks)
	if err != nil {
		return 0
	}
	return estimateBytes(len(data))
}
