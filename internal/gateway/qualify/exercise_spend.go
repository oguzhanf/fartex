package qualify

import (
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/oguzhanf/fartex/internal/gateway"
)

// ExerciseBuckets are disjoint. Output already includes billed reasoning.
type ExerciseBuckets struct {
	Input, Write5, Write60, Read, Output int64
}

// ExerciseSpendLine describes one priced role and route. Use separate lines
// for count requests, fallback and repeated lanes. Expected and Maximum are
// per-attempt token quantities. Prices are currency micros per million tokens
// on PriceDate (YYYY-MM-DD), and FeeMicros is charged on every attempt.
type ExerciseSpendLine struct {
	Lane, Route, Currency, PriceDate string
	Role                             gateway.AgentRole
	PlannedAttempts, MaxAttempts     int64
	Expected, Maximum, Prices        ExerciseBuckets
	FeeMicros                        int64
}

type ExerciseCharge struct {
	ExpectedMicros, MaxMicros int64
}

type ExerciseEstimate struct {
	ExerciseCharge
	Currency        string
	RemainingMicros int64
	Lanes           map[string]ExerciseCharge
	Assumptions     []ExerciseSpendLine
}

// EstimateExercise bounds the supplied plan, without authorizing dispatch.
// A replay line has no other fields. Only replay may use a zero ceiling.
func EstimateExercise(lines []ExerciseSpendLine, ceilingMicros int64) (ExerciseEstimate, error) {
	if len(lines) == 0 || ceilingMicros < 0 {
		return ExerciseEstimate{}, errors.New("missing exercise plan or invalid ceiling")
	}
	total := ExerciseEstimate{RemainingMicros: ceilingMicros, Lanes: make(map[string]ExerciseCharge)}
	for _, line := range lines {
		if line == (ExerciseSpendLine{Lane: "replay"}) {
			total.Lanes[line.Lane] = ExerciseCharge{}
			continue
		}
		if total.Currency != "" && total.Currency != line.Currency {
			return ExerciseEstimate{}, errors.New("mixed exercise currencies")
		}
		charge, err := line.estimate()
		if err != nil {
			return ExerciseEstimate{}, err
		}
		// Checking the remaining ceiling before adding also bounds every
		// subtotal because 0 <= expected <= maximum for every line.
		if charge.MaxMicros > total.RemainingMicros {
			return ExerciseEstimate{}, errors.New("exercise exceeds spend ceiling")
		}
		total.Currency = line.Currency
		total.RemainingMicros -= charge.MaxMicros
		total.ExpectedMicros += charge.ExpectedMicros
		total.MaxMicros += charge.MaxMicros
		lane := total.Lanes[line.Lane]
		lane.ExpectedMicros += charge.ExpectedMicros
		lane.MaxMicros += charge.MaxMicros
		total.Lanes[line.Lane] = lane
	}
	total.Assumptions = slices.Clone(lines)
	return total, nil
}

func (l ExerciseSpendLine) estimate() (ExerciseCharge, error) {
	_, dateErr := time.Parse(time.DateOnly, l.PriceDate)
	if l.Lane == "" || l.Lane == "replay" || strings.TrimSpace(l.Lane) != l.Lane ||
		l.Route == "" || strings.TrimSpace(l.Route) != l.Route ||
		(l.Role != gateway.AgentRoleLead && l.Role != gateway.AgentRoleAnalysis && l.Role != gateway.AgentRoleBulkExtraction) ||
		len(l.Currency) != 3 || strings.Trim(l.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" || dateErr != nil ||
		l.PlannedAttempts < 0 || l.MaxAttempts <= 0 || l.MaxAttempts < l.PlannedAttempts ||
		l.FeeMicros < 0 || l.Prices.Input <= 0 || l.Maximum == (ExerciseBuckets{}) {
		return ExerciseCharge{}, errors.New("invalid exercise spend assumptions")
	}
	e, m, p := l.Expected, l.Maximum, l.Prices
	var expected, maximum big.Int
	for _, b := range []struct{ planned, limit, price, floor int64 }{
		{e.Input, m.Input, p.Input, 0},
		{e.Write5, m.Write5, p.Write5, p.Input},
		{e.Write60, m.Write60, p.Write60, p.Input},
		{e.Read, m.Read, p.Read, p.Input},
		{e.Output, m.Output, p.Output, 0},
	} {
		if b.planned < 0 || b.limit < b.planned || b.price < 0 || (b.limit > 0 && b.price == 0) {
			return ExerciseCharge{}, errors.New("invalid token cap or missing price")
		}
		expected.Add(&expected, new(big.Int).Mul(big.NewInt(b.planned), big.NewInt(b.price)))
		// Reserve at least uncached input cost, retaining write premiums.
		maximum.Add(&maximum, new(big.Int).Mul(big.NewInt(b.limit), big.NewInt(max(b.price, b.floor))))
	}
	// Round up once per line, after multiplying by attempts. Intermediate
	// products may exceed int64 even when the result fits.
	charge := func(tokens *big.Int, attempts int64) {
		n := big.NewInt(attempts)
		tokens.Mul(tokens, n)
		tokens.Add(tokens, big.NewInt(999_999))
		tokens.Quo(tokens, big.NewInt(1_000_000))
		tokens.Add(tokens, n.Mul(n, big.NewInt(l.FeeMicros)))
	}
	charge(&expected, l.PlannedAttempts)
	charge(&maximum, l.MaxAttempts)
	if !maximum.IsInt64() {
		return ExerciseCharge{}, errors.New("exercise cost overflow")
	}
	return ExerciseCharge{ExpectedMicros: expected.Int64(), MaxMicros: maximum.Int64()}, nil
}
