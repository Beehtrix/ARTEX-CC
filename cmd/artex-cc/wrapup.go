package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/config"
	"github.com/SREsAreHumanToo/ARTEX-CC/store"
	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

const wrapupSignalTimeout = 10 * time.Second

// maxResetsAhead bounds --resets-at, so a unit mistake such as
// milliseconds cannot keep a wrap-up alive for years.
const maxResetsAhead = 31 * 24 * time.Hour

func cmdWrapup(args []string) {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	os.Exit(runWrapup(args, os.Getenv, os.Stderr))
}

func wrapupUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: artex-cc wrapup <command> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "  signal  Set or clear one automatic wrap-up window from a usage figure")
}

func runWrapup(args []string, getenv func(string) string, stderr io.Writer) int {
	if len(args) == 0 {
		wrapupUsage(stderr)
		return 1
	}
	switch args[0] {
	case "signal":
		return wrapupSignal(args[1:], getenv, stderr)
	case "-h", "--help", "help":
		wrapupUsage(stderr)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown wrapup command: %s\n", args[0])
		wrapupUsage(stderr)
		return 1
	}
}

type signalRequest struct {
	pg          string
	dataDir     string
	window      string
	level       string
	utilization *float64
	resetsAt    *time.Time
	reason      string
	source      string
}

var signalWindows = []string{tools.WindowFiveHour, tools.WindowSevenDay, tools.WindowSpend, tools.WindowBudget}

func parseSignalArgs(args []string, now time.Time, stderr io.Writer) (signalRequest, int, bool) {
	fs := flag.NewFlagSet("wrapup signal", flag.ContinueOnError)
	var req signalRequest
	fs.StringVar(&req.pg, "pg", "", "PostgreSQL connection string (or ARTEX_PG env)")
	fs.StringVar(&req.dataDir, "data", ".", "data directory holding the engagement's .artex.json")
	fs.StringVar(&req.window, "window", "", "window: "+strings.Join(signalWindows, ", ")+" (required)")
	fs.StringVar(&req.level, "level", "", "level to set: none, soft or hard (default: from the utilization)")
	utilFlag := fs.String("utilization", "", "fraction of the window used, from 0 to 1")
	pctFlag := fs.String("used-percentage", "", "percentage of the window used, from 0 to 100 (above 100 counts as 100)")
	resetsFlag := fs.String("resets-at", "", "when the window resets: Unix epoch seconds or RFC 3339, at most 31 days ahead; a past time counts as none")
	fs.StringVar(&req.reason, "reason", "", "reason agents see, up to 500 characters (default names the window and level; keep it stable)")
	fs.StringVar(&req.source, "source", "cli", "what sent the signal, shown with the state, up to 100 characters")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return req, code, false
	}
	fail := func(format string, a ...any) (signalRequest, int, bool) {
		fmt.Fprintf(stderr, format+"\n", a...)
		return req, 2, false
	}
	if fs.NArg() > 0 {
		return fail("unexpected argument: %s", fs.Arg(0))
	}
	if !slices.Contains(signalWindows, req.window) {
		return fail("--window must be one of %s (manual requests use the web UI or request_wrapup)", strings.Join(signalWindows, ", "))
	}
	if req.level != "" && !slices.Contains(tools.WrapupLevels, req.level) {
		return fail("--level must be one of %s", strings.Join(tools.WrapupLevels, ", "))
	}
	switch {
	case *utilFlag != "" && *pctFlag != "":
		return fail("pass --utilization or --used-percentage, not both")
	case *utilFlag != "":
		u, err := strconv.ParseFloat(*utilFlag, 64)
		if err != nil || math.IsNaN(u) || math.IsInf(u, 0) || u < 0 || u > 1 {
			return fail("--utilization must be a fraction from 0 to 1, got %q", *utilFlag)
		}
		req.utilization = &u
	case *pctFlag != "":
		p, err := strconv.ParseFloat(*pctFlag, 64)
		if err != nil || math.IsNaN(p) || math.IsInf(p, 0) || p < 0 {
			return fail("--used-percentage must be a number from 0 to 100, got %q", *pctFlag)
		}
		u := min(p, 100) / 100
		req.utilization = &u
	}
	if req.level == "" && req.utilization == nil {
		return fail("pass --utilization, --used-percentage or --level")
	}
	if *resetsFlag != "" {
		at, err := parseResetsAt(*resetsFlag)
		if err != nil {
			return fail("%v", err)
		}
		if at.After(now.Add(maxResetsAhead)) {
			return fail("--resets-at %s is more than 31 days ahead", at.Format(time.RFC3339))
		}
		if at.After(now) {
			req.resetsAt = &at
		}
	}
	return req, 0, true
}

func parseResetsAt(s string) (time.Time, error) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n <= 0 {
			return time.Time{}, fmt.Errorf("--resets-at must be a positive epoch, got %q", s)
		}
		return time.Unix(n, 0).UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("--resets-at must be Unix epoch seconds or RFC 3339, got %q", s)
	}
	return t.UTC(), nil
}

// signal builds the WrapupSignal, deriving the level from the utilization
// when --level is absent.
func (r signalRequest) signal(th tools.WrapupThresholds) tools.WrapupSignal {
	level := r.level
	if level == "" {
		level = th.WrapupLevelForUtilization(r.window, *r.utilization)
	}
	reason := r.reason
	if reason == "" && level != tools.WrapupNone {
		reason = fmt.Sprintf("%s usage reached the %s wrap-up threshold", r.window, level)
	}
	return tools.WrapupSignal{
		Level:       level,
		Reason:      reason,
		Source:      r.source,
		Window:      r.window,
		Utilization: r.utilization,
		ResetsAt:    r.resetsAt,
	}
}

func wrapupSignal(args []string, getenv func(string) string, stderr io.Writer) int {
	req, code, ok := parseSignalArgs(args, time.Now(), stderr)
	if !ok {
		return code
	}
	auto, err := tools.ParseWrapupSetting(getenv("ARTEX_WRAPUP"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if !auto {
		return 0
	}
	th := tools.DefaultWrapupThresholds
	if req.level == "" {
		if th, err = tools.ParseWrapupThresholds(getenv); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	sig := req.signal(th)
	if err := sig.Validate(); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	dsn := req.pg
	if dsn == "" {
		dsn = getenv("ARTEX_PG")
	}
	if dsn == "" {
		fmt.Fprintln(stderr, "--pg or ARTEX_PG is required")
		return 1
	}
	eng, err := config.LoadEngagement(req.dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "failed to load engagement config: %v\n", err)
		return 1
	}
	if eng.ExplorationID <= 0 {
		fmt.Fprintf(stderr, "no engagement in %s: run artex-cc init there or pass --data\n", req.dataDir)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), wrapupSignalTimeout)
	defer cancel()
	s, err := store.OpenExisting(ctx, dsn)
	if errors.Is(err, store.ErrSchemaMismatch) {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "failed to open store: %v\n", err)
		return 1
	}
	defer s.Close()
	if _, err := tools.SignalWrapup(ctx, s, eng.ExplorationID, sig); err != nil {
		fmt.Fprintf(stderr, "wrap-up signal failed: %v\n", err)
		return 1
	}
	if err := s.PublishChange(ctx, store.NewChange(store.NewChangeOrigin(), "wrapup_signal", eng.TaskID, eng.ExplorationID, nil)); err != nil {
		fmt.Fprintf(stderr, "wrap-up state saved, but notifying the web UI failed: %v\n", err)
		return 1
	}
	return 0
}
