package httpapi

import "testing"

func TestParseCostAmountRejectsNonFiniteAndOutOfRangeValues(t *testing.T) {
	for _, raw := range []string{"NaN", "Inf", "-Inf", "1e309", "-1", "1001k"} {
		if got, err := parseCostAmount(raw); err == nil {
			t.Errorf("parseCostAmount(%q) = %v, want an error", raw, got)
		}
	}
	for raw, want := range map[string]float64{"0": 0, "12.5": 12.5, "1.5k": 1500, "1m": teamQuotaMaxCost} {
		got, err := parseCostAmount(raw)
		if err != nil || got != want {
			t.Errorf("parseCostAmount(%q) = %v, %v; want %v, nil", raw, got, err, want)
		}
	}
}

func TestParseTokenAmountRejectsMultiplicationOverflow(t *testing.T) {
	for _, raw := range []string{"1000001m", "55340232221128710k", "1.1", "NaN", "Inf"} {
		if got, err := parseTokenAmount(raw); err == nil {
			t.Errorf("parseTokenAmount(%q) = %d, want an error", raw, got)
		}
	}
	for raw, want := range map[string]int64{"1.5m": 1_500_000, "1.5k": 1_500, "500": 500} {
		if got, err := parseTokenAmount(raw); err != nil || got != want {
			t.Errorf("parseTokenAmount(%q) = %d, %v; want %d, nil", raw, got, err, want)
		}
	}
}
