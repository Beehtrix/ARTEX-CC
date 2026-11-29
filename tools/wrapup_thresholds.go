package tools

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// WrapupThresholds are the utilization fractions at which an automatic
// window reaches soft and hard. WeeklySoft replaces Soft for seven_day.
type WrapupThresholds struct {
	Soft       float64
	Hard       float64
	WeeklySoft float64
}

// DefaultWrapupThresholds apply when ARTEX_WRAPUP_SOFT, ARTEX_WRAPUP_HARD
// and ARTEX_WRAPUP_WEEKLY_SOFT are unset.
var DefaultWrapupThresholds = WrapupThresholds{Soft: 0.85, Hard: 0.95, WeeklySoft: 0.95}

// WrapupLevelForUtilization maps a window's utilization fraction to the
// level an automatic source signals. Usage-limit windows are hard from
// Hard; spend and budget are hard only at their cap, since crossing it is
// the operator's own limit rather than the plan's. Soft starts at Soft, or
// WeeklySoft for seven_day.
func (t WrapupThresholds) WrapupLevelForUtilization(window string, utilization float64) string {
	soft, hard := t.Soft, t.Hard
	switch window {
	case WindowSevenDay:
		soft = t.WeeklySoft
	case WindowSpend, WindowBudget:
		hard = 1
	}
	switch {
	case utilization >= hard:
		return WrapupHard
	case utilization >= soft:
		return WrapupSoft
	}
	return WrapupNone
}

// ParseWrapupThresholds reads the threshold variables through getenv. Each
// is a fraction above 0 and at most 1. An unset soft threshold defaults to
// the lower of its default and the hard threshold; a soft threshold set
// above the hard one is an error.
func ParseWrapupThresholds(getenv func(string) string) (WrapupThresholds, error) {
	parse := func(name string) (float64, bool, error) {
		s := strings.TrimSpace(getenv(name))
		if s == "" {
			return 0, false, nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || f <= 0 || f > 1 {
			return 0, false, fmt.Errorf("%s=%q is not a fraction above 0 and at most 1", name, s)
		}
		return f, true, nil
	}
	t := DefaultWrapupThresholds
	if f, ok, err := parse("ARTEX_WRAPUP_HARD"); err != nil {
		return WrapupThresholds{}, err
	} else if ok {
		t.Hard = f
	}
	for _, v := range []struct {
		name string
		dst  *float64
	}{
		{"ARTEX_WRAPUP_SOFT", &t.Soft},
		{"ARTEX_WRAPUP_WEEKLY_SOFT", &t.WeeklySoft},
	} {
		f, ok, err := parse(v.name)
		switch {
		case err != nil:
			return WrapupThresholds{}, err
		case !ok:
			*v.dst = min(*v.dst, t.Hard)
		case f > t.Hard:
			return WrapupThresholds{}, fmt.Errorf("%s=%g is above ARTEX_WRAPUP_HARD=%g", v.name, f, t.Hard)
		default:
			*v.dst = f
		}
	}
	return t, nil
}

// Validate applies ParseWrapupThresholds's rules to thresholds set another
// way, such as in the web UI's settings: each is a fraction above 0 and at
// most 1, and neither soft threshold is above Hard.
func (t WrapupThresholds) Validate() error {
	for _, v := range []struct {
		name string
		f    float64
	}{{"soft", t.Soft}, {"hard", t.Hard}, {"weekly soft", t.WeeklySoft}} {
		if math.IsNaN(v.f) || v.f <= 0 || v.f > 1 {
			return fmt.Errorf("the %s wrap-up threshold %g is not a fraction above 0 and at most 1", v.name, v.f)
		}
	}
	if t.Soft > t.Hard || t.WeeklySoft > t.Hard {
		return fmt.Errorf("a soft wrap-up threshold (%g, weekly %g) is above the hard one (%g)", t.Soft, t.WeeklySoft, t.Hard)
	}
	return nil
}
