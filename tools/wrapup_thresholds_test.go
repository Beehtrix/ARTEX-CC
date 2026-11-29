package tools

import (
	"strings"
	"testing"
)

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
		{WindowSpend, 0.84, WrapupNone},
		{WindowSpend, 0.86, WrapupSoft},
		{WindowSpend, 0.99, WrapupSoft},
		{WindowSpend, 1, WrapupHard},
		{WindowBudget, 0.96, WrapupSoft},
		{WindowBudget, 1, WrapupHard},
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
	if got := weekly.WrapupLevelForUtilization(WindowBudget, 0.6); got != WrapupSoft {
		t.Errorf("budget uses Soft: got %s at 0.6", got)
	}
}

func TestParseWrapupThresholds(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	ok := []struct {
		env  map[string]string
		want WrapupThresholds
	}{
		{nil, DefaultWrapupThresholds},
		{map[string]string{"ARTEX_WRAPUP_SOFT": "0.7", "ARTEX_WRAPUP_HARD": " 0.9 ", "ARTEX_WRAPUP_WEEKLY_SOFT": "0.8"},
			WrapupThresholds{Soft: 0.7, Hard: 0.9, WeeklySoft: 0.8}},
		{map[string]string{"ARTEX_WRAPUP_HARD": "0.8"}, WrapupThresholds{Soft: 0.8, Hard: 0.8, WeeklySoft: 0.8}},
		{map[string]string{"ARTEX_WRAPUP_HARD": "0.9"}, WrapupThresholds{Soft: 0.85, Hard: 0.9, WeeklySoft: 0.9}},
		{map[string]string{"ARTEX_WRAPUP_HARD": "0.9", "ARTEX_WRAPUP_SOFT": "0.9"}, WrapupThresholds{Soft: 0.9, Hard: 0.9, WeeklySoft: 0.9}},
	}
	for _, c := range ok {
		got, err := ParseWrapupThresholds(env(c.env))
		if err != nil || got != c.want {
			t.Errorf("%v: %+v, %v; want %+v", c.env, got, err, c.want)
		}
	}

	bad := []struct {
		env  map[string]string
		name string
	}{
		{map[string]string{"ARTEX_WRAPUP_SOFT": "85"}, "ARTEX_WRAPUP_SOFT"},
		{map[string]string{"ARTEX_WRAPUP_SOFT": "0"}, "ARTEX_WRAPUP_SOFT"},
		{map[string]string{"ARTEX_WRAPUP_SOFT": "NaN"}, "ARTEX_WRAPUP_SOFT"},
		{map[string]string{"ARTEX_WRAPUP_HARD": "nan"}, "ARTEX_WRAPUP_HARD"},
		{map[string]string{"ARTEX_WRAPUP_HARD": "x"}, "ARTEX_WRAPUP_HARD"},
		{map[string]string{"ARTEX_WRAPUP_WEEKLY_SOFT": "Inf"}, "ARTEX_WRAPUP_WEEKLY_SOFT"},
		{map[string]string{"ARTEX_WRAPUP_SOFT": "0.9", "ARTEX_WRAPUP_HARD": "0.88", "ARTEX_WRAPUP_WEEKLY_SOFT": "0.85"}, "ARTEX_WRAPUP_SOFT=0.9 is above ARTEX_WRAPUP_HARD=0.88"},
		{map[string]string{"ARTEX_WRAPUP_WEEKLY_SOFT": "0.99"}, "ARTEX_WRAPUP_WEEKLY_SOFT=0.99 is above ARTEX_WRAPUP_HARD=0.95"},
	}
	for _, c := range bad {
		_, err := ParseWrapupThresholds(env(c.env))
		if err == nil || !strings.Contains(err.Error(), c.name) {
			t.Errorf("%v: error %v, want one naming %q", c.env, err, c.name)
		}
	}
}

func TestWrapupThresholdsValidate(t *testing.T) {
	t.Parallel()
	if err := DefaultWrapupThresholds.Validate(); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if err := (WrapupThresholds{Soft: 0.9, Hard: 0.9, WeeklySoft: 0.9}).Validate(); err != nil {
		t.Errorf("soft equal to hard: %v", err)
	}
	for _, th := range []WrapupThresholds{
		{Soft: 0, Hard: 0.95, WeeklySoft: 0.95},
		{Soft: 0.85, Hard: 1.2, WeeklySoft: 0.95},
		{Soft: 0.96, Hard: 0.95, WeeklySoft: 0.9},
		{Soft: 0.85, Hard: 0.9, WeeklySoft: 0.95},
	} {
		if err := th.Validate(); err == nil {
			t.Errorf("%+v: no error", th)
		}
	}
}
