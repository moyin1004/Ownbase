package engine

import "testing"

func TestNotionFormulaComparisonFunctions(t *testing.T) {
	formula, err := CompileNotionFormula(`if(prop("value") == 0 or empty(prop("value")), "and or not", format(round(prop("value")*100)) + substring("◼◼◼", 0, ceil(prop("value")*5)))`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		value float64
		want  string
	}{{0, "and or not"}, {0.32, "32◼◼"}} {
		got, err := formula.Evaluate(func(string) (any, error) { return tc.value, nil })
		if err != nil || got != tc.want {
			t.Fatalf("value %v produced %v, %v", tc.value, got, err)
		}
	}
	dependent, err := CompileNotionFormula(`hour(now())`)
	if err != nil || !dependent.UsesClock {
		t.Fatalf("failed to identify a clock-dependent formula: %v", err)
	}
	if _, err := CompileNotionFormula(`if(true, 1, unsupported(2))`); err == nil {
		t.Fatal("unsupported function should be recognized before checking records")
	}
	blank, err := CompileNotionFormula(`if(empty(prop("amount")), prop("amount") + 4, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	value, err := blank.Evaluate(func(string) (any, error) { return NotionEmptyNumber{}, nil })
	if err != nil || value != float64(4) {
		t.Fatalf("blank numeric input produced %v, %v", value, err)
	}
}
