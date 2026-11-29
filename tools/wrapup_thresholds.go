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
// level an automatic source signals: hard at or above Hard, soft at or
// above the window's soft threshold, none below.
func (t WrapupThresholds) WrapupLevelForUtilization(window string, utilization float64) string {
	soft := t.Soft
	if window == WindowSevenDay {
		soft = t.WeeklySoft
	}
	switch {
	case utilization >= t.Hard:
		return WrapupHard
	case utilization >= soft:
		return WrapupSoft
	}
	return WrapupNone
}

// ParseWrapupThresholds reads the threshold variables through getenv,
// keeping the default for each one unset. Each is a fraction above 0 and
// at most 1, and neither soft threshold may exceed the hard one.
func ParseWrapupThresholds(getenv func(string) string) (WrapupThresholds, error) {
	t := DefaultWrapupThresholds
	for _, v := range []struct {
		name string
		dst  *float64
	}{
		{"ARTEX_WRAPUP_SOFT", &t.Soft},
		{"ARTEX_WRAPUP_HARD", &t.Hard},
		{"ARTEX_WRAPUP_WEEKLY_SOFT", &t.WeeklySoft},
	} {
		s := strings.TrimSpace(getenv(v.name))
		if s == "" {
			continue
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || f <= 0 || f > 1 {
			return WrapupThresholds{}, fmt.Errorf("%s=%q is not a fraction above 0 and at most 1", v.name, s)
		}
		*v.dst = f
	}
	if t.Soft > t.Hard || t.WeeklySoft > t.Hard {
		return WrapupThresholds{}, fmt.Errorf("wrap-up soft thresholds (%g, weekly %g) must not exceed the hard threshold (%g)", t.Soft, t.WeeklySoft, t.Hard)
	}
	return t, nil
}
