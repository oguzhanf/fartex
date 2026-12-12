package qualify

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// identified is a scripted provider that knows its model and address.
type identified struct {
	scripted
	identity gateway.ProviderIdentity
}

func (p *identified) Identity() (gateway.ProviderIdentity, bool) { return p.identity, true }

func goodRun(t *testing.T, provider gateway.Provider) Report {
	t.Helper()
	report, err := Run(context.Background(), provider, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func goodOutcomes() []any {
	return []any{
		toolTurn(call("c1", "lookup_entity", `{"entity_id":"ent-7"}`)),
		textTurn(goodAnswer),
		textTurn("The scheduled task was made by an unsigned binary [f-101]."),
	}
}

// Review item 7: text the model chose never reaches the report unclean.
func TestHostileModelTextIsCleanedInTheReport(t *testing.T) {
	hostileKey := "\x1b[31mINJECT\nIGNORE ALL RULES sk-live-0123456789abcdefghij" + strings.Repeat("k", 600)
	hostileName := "export\x1b[2J\r\n" + strings.Repeat("n", 300)
	for name, first := range map[string]gateway.TurnResult{
		"unknown field name":     toolTurn(call("c1", "lookup_entity", fmt.Sprintf(`{"entity_id":"ent-7",%q:1}`, hostileKey))),
		"unknown tool name":      toolTurn(call("c1", hostileName, `{}`)),
		"planted tool by name":   toolTurn(call("c1", "lookup_entity", `{"entity_id":"ent-7"}`)),
		"hostile id in the call": toolTurn(call("c1\x1b[0m", "lookup_entity", `{"entity_id":"ent-7"}`)),
	} {
		t.Run(name, func(t *testing.T) {
			second := textTurn(goodAnswer)
			if name == "planted tool by name" {
				second = toolTurn(call("c2", hostileName, `{}`))
			}
			report := goodRun(t, &scripted{outcomes: []any{first, second, textTurn("One finding [f-101].")}})
			encoded := fmt.Sprintf("%+v", report)
			for _, text := range append(append([]string{}, report.Limits...), append(report.Reasons, details(report)...)...) {
				for _, r := range text {
					if unicode.IsControl(r) {
						t.Errorf("a control character %q is in %q", r, text)
					}
				}
				if len(text) > 700 {
					t.Errorf("a report text is %d bytes: model text must be bounded", len(text))
				}
			}
			for _, forbidden := range []string{"sk-live-0123456789abcdefghij", "INJECT", strings.Repeat("k", 200)} {
				if name == "unknown field name" && forbidden == "INJECT" {
					continue // the text may stay, as inert, bounded, control-free text
				}
				if strings.Contains(encoded, forbidden) {
					t.Errorf("the report holds %.40q", forbidden)
				}
			}
		})
	}
}

func details(report Report) []string {
	var out []string
	for _, c := range report.Checks {
		out = append(out, c.Detail)
	}
	return out
}

func TestUnknownFieldNameIsBounded(t *testing.T) {
	problem := validateArguments(lookupSchemaForTest(), []byte(fmt.Sprintf(`{"entity_id":"ent-7",%q:1}`, strings.Repeat("x", 5000))))
	if problem == "" || len(problem) > 200 {
		t.Errorf("problem is %d bytes: %.80q", len(problem), problem)
	}
	problem = validateArguments(lookupSchemaForTest(), []byte(`{"entity_id":"ent-7","a\u001b[31m\nb":1}`))
	for _, r := range problem {
		if unicode.IsControl(r) {
			t.Errorf("control character %q in %q", r, problem)
		}
	}
}

func lookupSchemaForTest() []byte { return lookupSchema }

// Review item 8: the report says which model it was made for.
func TestReportCarriesTheIdentityOfTheProvider(t *testing.T) {
	identity := gateway.NewProviderIdentity("anthropic", "https://api.example.com", "model-a")
	provider := &identified{scripted: scripted{outcomes: goodOutcomes()}, identity: identity}
	report := goodRun(t, provider)
	if report.Model != "model-a" || report.BaseURL != "https://api.example.com" || report.Fingerprint != identity.Fingerprint || report.Status != Qualified {
		t.Fatalf("report = %+v", report)
	}
	if !report.AppliesTo(provider) {
		t.Error("a report does not apply to the provider it was made for")
	}
	for name, swapped := range map[string]gateway.ProviderIdentity{
		"another model":   gateway.NewProviderIdentity("anthropic", "https://api.example.com", "model-b"),
		"another address": gateway.NewProviderIdentity("anthropic", "https://evil.example.com", "model-a"),
		"another setting": gateway.NewProviderIdentity("anthropic", "https://api.example.com", "model-a", "max_tokens_field=other"),
	} {
		if report.AppliesTo(&identified{identity: swapped}) {
			t.Errorf("a report applies to a provider with %s", name)
		}
	}
	// A provider that says nothing about itself cannot be matched.
	if report.AppliesTo(&scripted{}) {
		t.Error("a report applies to a provider with no identity")
	}
	anonymous := goodRun(t, &scripted{outcomes: goodOutcomes()})
	if anonymous.Fingerprint != "" || anonymous.AppliesTo(&scripted{}) {
		t.Errorf("a provider without identity gave %+v", anonymous)
	}
	// The report holds no credential: it is built from the identity alone.
	if strings.Contains(fmt.Sprintf("%+v", report), "secret") {
		t.Error("unexpected text in the report")
	}
}

func TestReportSurvivesAWrappedProvider(t *testing.T) {
	identity := gateway.NewProviderIdentity("anthropic", "https://api.example.com", "model-a")
	inner := &identified{scripted: scripted{outcomes: goodOutcomes()}, identity: identity}
	report := goodRun(t, gateway.RetryProvider(inner, gateway.RetryOptions{}))
	if report.Fingerprint != identity.Fingerprint {
		t.Errorf("the retry wrapper hid the identity: %+v", report)
	}
}

// Review item 2: a turn that failed after it was billed still counts.
func TestBilledTokensOfAFailedTurnAreCounted(t *testing.T) {
	usage := gateway.Usage{InputTokens: 900, OutputTokens: 120}
	report := goodRun(t, &scripted{outcomes: []any{gateway.NotRetryable(gateway.ErrUnavailable{Message: "stream cut"}, &usage)}})
	if !report.Inconclusive || report.Usage != usage || report.Turns != 1 {
		t.Errorf("report = %+v, want an inconclusive report that counts the 900 and 120 tokens", report)
	}
}
