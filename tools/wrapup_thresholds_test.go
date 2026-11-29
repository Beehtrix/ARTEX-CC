package tools

import "testing"

func TestWrapupLevelForUtilization(t *testing.T) {
	d := DefaultWrapupThresholds
	cases := []struct {
		window string
		util   float64
		want   string
	}{
		{WindowFiveHour, 0, WrapupNone},
		{WindowFiveHour, 0.8499, WrapupNone},
		{WindowFiveHour, 0.85, WrapupSoft},
		{WindowFiveHour, 0.94, WrapupSoft},
		{WindowFiveHour, 0.95, WrapupHard},
		{WindowFiveHour, 1, WrapupHard},
		{WindowSevenDay, 0.9, WrapupNone},
		{WindowSevenDay, 0.95, WrapupHard},
		{WindowSpend, 0.86, WrapupSoft},
		{WindowBudget, 0.96, WrapupHard},
	}
	for _, c := range cases {
		if got := d.WrapupLevelForUtilization(c.window, c.util); got != c.want {
			t.Errorf("%s at %v = %s, want %s", c.window, c.util, got, c.want)
		}
	}

	weekly := WrapupThresholds{Soft: 0.5, Hard: 0.9, WeeklySoft: 0.8}
	if got := weekly.WrapupLevelForUtilization(WindowSevenDay, 0.85); got != WrapupSoft {
		t.Errorf("seven_day with WeeklySoft 0.8 at 0.85 = %s, want soft", got)
	}
	if got := weekly.WrapupLevelForUtilization(WindowSevenDay, 0.6); got != WrapupNone {
		t.Errorf("seven_day ignores Soft: got %s at 0.6", got)
	}
}

func TestParseWrapupThresholds(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	got, err := ParseWrapupThresholds(env(nil))
	if err != nil || got != DefaultWrapupThresholds {
		t.Fatalf("defaults: %+v, %v", got, err)
	}
	got, err = ParseWrapupThresholds(env(map[string]string{
		"ARTEX_WRAPUP_SOFT": "0.7", "ARTEX_WRAPUP_HARD": " 0.9 ", "ARTEX_WRAPUP_WEEKLY_SOFT": "0.8",
	}))
	if err != nil || got != (WrapupThresholds{Soft: 0.7, Hard: 0.9, WeeklySoft: 0.8}) {
		t.Fatalf("overrides: %+v, %v", got, err)
	}
	for _, bad := range []map[string]string{
		{"ARTEX_WRAPUP_SOFT": "85"},
		{"ARTEX_WRAPUP_SOFT": "0"},
		{"ARTEX_WRAPUP_HARD": "nan"},
		{"ARTEX_WRAPUP_HARD": "x"},
		{"ARTEX_WRAPUP_HARD": "0.8"},
		{"ARTEX_WRAPUP_WEEKLY_SOFT": "0.99"},
	} {
		if _, err := ParseWrapupThresholds(env(bad)); err == nil {
			t.Errorf("%v: expected an error", bad)
		}
	}
}
