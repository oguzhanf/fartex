package qualify

import (
	"math"
	"testing"

	"github.com/oguzhanf/fartex/internal/gateway"
)

func TestM5QualificationSpend(t *testing.T) {
	primary := ExerciseSpendLine{
		Lane: "reference", Route: "primary", Role: gateway.AgentRoleLead,
		Currency: "USD", PriceDate: "2026-12-14", PlannedAttempts: 2, MaxAttempts: 3,
		Expected:  ExerciseBuckets{Input: 1, Write5: 2, Write60: 3, Read: 4, Output: 5},
		Maximum:   ExerciseBuckets{Input: 2, Write5: 3, Write60: 4, Read: 5, Output: 6},
		Prices:    ExerciseBuckets{Input: 10_000_000, Write5: 12_000_000, Write60: 20_000_000, Read: 1_000_000, Output: 30_000_000},
		FeeMicros: 3,
	}
	fallback := ExerciseSpendLine{
		Lane: "fallback", Route: "alternate", Role: gateway.AgentRoleLead,
		Currency: "USD", PriceDate: "2026-12-14", MaxAttempts: 2,
		Maximum: ExerciseBuckets{Input: 2}, Prices: ExerciseBuckets{Input: 8_000_000}, FeeMicros: 1,
	}
	count := ExerciseSpendLine{
		Lane: "reference", Route: "count", Role: gateway.AgentRoleAnalysis,
		Currency: "USD", PriceDate: "2026-12-14", PlannedAttempts: 3, MaxAttempts: 3,
		Expected: ExerciseBuckets{Input: 1}, Maximum: ExerciseBuckets{Input: 1}, Prices: ExerciseBuckets{Input: 400_001},
	}
	lines := []ExerciseSpendLine{primary, fallback, count, {Lane: "replay"}}
	// Primary 2*(10+24+60+4+150+3), reserve 3*(20+36+80+50+180+3).
	// Add ceil(3*0.400001) for counts and reserve 2*(16+1) for fallback.
	got, err := EstimateExercise(lines, 1150)
	if err != nil || got.Currency != "USD" || got.ExpectedMicros != 504 || got.MaxMicros != 1143 ||
		got.RemainingMicros != 7 || len(got.Lanes) != 3 ||
		got.Lanes["reference"] != (ExerciseCharge{ExpectedMicros: 504, MaxMicros: 1109}) ||
		got.Lanes["fallback"] != (ExerciseCharge{MaxMicros: 34}) || got.Lanes["replay"] != (ExerciseCharge{}) {
		t.Fatalf("estimate %+v, err %v", got, err)
	}
	if _, err := EstimateExercise(lines, 1143); err != nil {
		t.Fatal("exact ceiling rejected", err)
	}
	if _, err := EstimateExercise(lines, 1142); err == nil {
		t.Fatal("maximum exceeds ceiling despite cheap expected use")
	}
	t.Run("single line reserve exceeds ceiling", func(t *testing.T) {
		// The expected 502 fits, but the maximum is 1107.
		if _, err := EstimateExercise([]ExerciseSpendLine{primary}, 1106); err == nil {
			t.Fatal("admitted primary without enough reserve for retries")
		}
	})
	lines[0].FeeMicros++
	if len(got.Assumptions) != 4 || got.Assumptions[0] != primary {
		t.Fatal("lost or mutable pricing assumptions")
	}
	for name, edit := range map[string]func(*ExerciseSpendLine){
		"missing price":     func(l *ExerciseSpendLine) { l.Prices.Write60 = 0 },
		"missing currency":  func(l *ExerciseSpendLine) { l.Currency = "" },
		"invalid date":      func(l *ExerciseSpendLine) { l.PriceDate = "2026-02-30" },
		"invalid role":      func(l *ExerciseSpendLine) { l.Role = "" },
		"missing route":     func(l *ExerciseSpendLine) { l.Route = "" },
		"negative fee":      func(l *ExerciseSpendLine) { l.FeeMicros = -1 },
		"negative quantity": func(l *ExerciseSpendLine) { l.Expected.Read = -1 },
		"low output cap":    func(l *ExerciseSpendLine) { l.Maximum.Output = 4 },
		"low attempt cap":   func(l *ExerciseSpendLine) { l.MaxAttempts = 1 },
		"overflow":          func(l *ExerciseSpendLine) { l.MaxAttempts = math.MaxInt64 },
		"replay with calls": func(l *ExerciseSpendLine) { l.Lane = "replay" },
	} {
		t.Run(name, func(t *testing.T) {
			line := primary
			edit(&line)
			if _, err := EstimateExercise([]ExerciseSpendLine{line}, math.MaxInt64); err == nil {
				t.Fatal("accepted invalid estimate")
			}
		})
	}
	fallback.Currency = "EUR"
	if _, err := EstimateExercise([]ExerciseSpendLine{primary, fallback}, 1200); err == nil {
		t.Fatal("combined distinct currencies")
	}
	count.Prices.Input = 1_000_000
	count.Maximum.Input = math.MaxInt64 / 3
	if estimate, err := EstimateExercise([]ExerciseSpendLine{count}, math.MaxInt64); err != nil || estimate.RemainingMicros != 1 {
		t.Fatalf("large intermediate product %+v, err %v", estimate, err)
	}
	if _, err := EstimateExercise([]ExerciseSpendLine{count, primary}, math.MaxInt64); err == nil {
		t.Fatal("aggregate overflow")
	}
}
