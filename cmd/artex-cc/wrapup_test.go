package main

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/SREsAreHumanToo/ARTEX-CC/config"
	"github.com/SREsAreHumanToo/ARTEX-CC/store"
	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func TestParseSignalArgs(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	ok := []struct {
		args  []string
		level string
		util  float64
		reset int64
	}{
		{[]string{"--window", "five_hour", "--utilization", "0.93", "--resets-at", "1795881600"}, "", 0.93, 1795881600},
		{[]string{"--window", "seven_day", "--used-percentage", "41.2"}, "", 0.412, 0},
		{[]string{"--window", "spend", "--used-percentage", "130"}, "", 1, 0},
		{[]string{"--window", "budget", "--level", "hard"}, "hard", -1, 0},
		{[]string{"--window", "five_hour", "--level", "none", "--resets-at", "2026-11-28T15:00:00Z"}, "none", -1, 1795878000},
		{[]string{"--window", "seven_day", "--level", "soft", "--resets-at", "2026-12-29T12:00:00Z"}, "soft", -1, 1798545600},
		{[]string{"--window", "five_hour", "--level", "soft", "--resets-at", "1738425600"}, "soft", -1, -1},
	}
	for _, c := range ok {
		var stderr bytes.Buffer
		req, code, parsed := parseSignalArgs(c.args, now, &stderr)
		if !parsed {
			t.Fatalf("%v: code %d, %s", c.args, code, stderr.String())
		}
		if req.level != c.level {
			t.Errorf("%v: level %q, want %q", c.args, req.level, c.level)
		}
		switch {
		case c.util < 0 && req.utilization != nil:
			t.Errorf("%v: utilization %v, want none", c.args, *req.utilization)
		case c.util >= 0 && (req.utilization == nil || *req.utilization < c.util-1e-9 || *req.utilization > c.util+1e-9):
			t.Errorf("%v: utilization %v, want %v", c.args, req.utilization, c.util)
		}
		switch {
		case c.reset < 0 && req.resetsAt != nil:
			t.Errorf("%v: past resets_at kept as %v, want none", c.args, req.resetsAt)
		case c.reset > 0 && (req.resetsAt == nil || req.resetsAt.Unix() != c.reset):
			t.Errorf("%v: resets_at %v, want %d", c.args, req.resetsAt, c.reset)
		}
	}

	bad := [][]string{
		{"--utilization", "0.5"},
		{"--window", "manual", "--level", "soft"},
		{"--window", "hourly", "--utilization", "0.5"},
		{"--window", "five_hour"},
		{"--window", "five_hour", "--utilization", "93"},
		{"--window", "five_hour", "--utilization", "-0.1"},
		{"--window", "five_hour", "--used-percentage", "-1"},
		{"--window", "five_hour", "--utilization", "0.5", "--used-percentage", "50"},
		{"--window", "five_hour", "--level", "medium"},
		{"--window", "five_hour", "--level", "soft", "--resets-at", "tomorrow"},
		{"--window", "five_hour", "--level", "soft", "--resets-at", "0"},
		{"--window", "five_hour", "--level", "soft", "--resets-at", "2026-12-29T12:00:01Z"},
		{"--window", "five_hour", "--level", "soft", "--resets-at", "1795881600000"},
		{"--window", "five_hour", "--utilization", "NaN"},
		{"--window", "five_hour", "--utilization", "Inf"},
		{"--window", "five_hour", "--used-percentage", "NaN"},
		{"--window", "five_hour", "--used-percentage", "+Inf"},
		{"--window", "five_hour", "--used-percentage", "-Inf"},
		{"--window", "five_hour", "--level", "soft", "extra"},
		{"--nope"},
	}
	for _, args := range bad {
		var stderr bytes.Buffer
		if _, code, parsed := parseSignalArgs(args, now, &stderr); parsed || code != 2 {
			t.Errorf("%v: parsed %v code %d, want a usage error", args, parsed, code)
		}
	}
}

func TestSignalRequestLevel(t *testing.T) {
	u := 0.9
	req := signalRequest{window: tools.WindowFiveHour, utilization: &u, source: "statusline"}
	sig := req.signal(tools.DefaultWrapupThresholds)
	if sig.Level != tools.WrapupSoft || sig.Reason != "five_hour usage reached the soft wrap-up threshold" {
		t.Errorf("five_hour 0.9: %+v", sig)
	}
	req.window = tools.WindowSevenDay
	if sig := req.signal(tools.DefaultWrapupThresholds); sig.Level != tools.WrapupNone || sig.Reason != "" {
		t.Errorf("seven_day 0.9: %+v", sig)
	}
	req.level, req.reason = tools.WrapupHard, "budget spent"
	if sig := req.signal(tools.DefaultWrapupThresholds); sig.Level != tools.WrapupHard || sig.Reason != "budget spent" {
		t.Errorf("explicit level: %+v", sig)
	}
}

func TestWrapupSignalOffAndErrors(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	run := func(m map[string]string, args ...string) (int, string) {
		var stderr bytes.Buffer
		code := runWrapup(args, env(m), &stderr)
		return code, stderr.String()
	}

	if code, out := run(map[string]string{"ARTEX_WRAPUP": "off"}, "signal", "--window", "five_hour", "--utilization", "0.99"); code != 0 || out != "" {
		t.Errorf("ARTEX_WRAPUP=off: code %d, stderr %q; want a silent no-op before any database access", code, out)
	}
	if code, _ := run(map[string]string{"ARTEX_WRAPUP": "maybe"}, "signal", "--window", "five_hour", "--utilization", "0.5"); code != 1 {
		t.Errorf("bad ARTEX_WRAPUP: code %d, want 1", code)
	}
	if code, out := run(nil, "signal", "--window", "five_hour", "--utilization", "0.5"); code != 1 || !strings.Contains(out, "ARTEX_PG") {
		t.Errorf("no dsn: code %d, %q", code, out)
	}
	if code, out := run(map[string]string{"ARTEX_PG": "postgres://unused", "ARTEX_WRAPUP_SOFT": "2"}, "signal", "--window", "five_hour", "--utilization", "0.5"); code != 1 || !strings.Contains(out, "ARTEX_WRAPUP_SOFT") {
		t.Errorf("bad threshold: code %d, %q", code, out)
	}
	dir := t.TempDir()
	if code, out := run(map[string]string{"ARTEX_PG": "postgres://unused"}, "signal", "--data", dir, "--window", "five_hour", "--level", "soft"); code != 1 || !strings.Contains(out, "no engagement") {
		t.Errorf("no engagement: code %d, %q", code, out)
	}
	for _, extra := range [][]string{
		{"--reason", strings.Repeat("r", tools.MaxWrapupReason+1)},
		{"--source", strings.Repeat("s", tools.MaxWrapupSource+1)},
	} {
		args := append([]string{"signal", "--data", dir, "--window", "five_hour", "--level", "soft"}, extra...)
		if code, out := run(nil, args...); code != 2 || !strings.Contains(out, tools.ErrInvalidWrapup.Error()) {
			t.Errorf("%s too long: code %d, %q; want exit 2 before any database access", extra[0], code, out)
		}
	}
	engDir := t.TempDir()
	if err := config.SaveEngagement(engDir, config.EngagementConfig{TaskID: 1, ExplorationID: 1}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if code, out := run(map[string]string{"ARTEX_PG": "postgres://qa:qa@127.0.0.1:1/qa?sslmode=disable"}, "signal", "--data", engDir, "--window", "five_hour", "--level", "soft"); code != 1 || !strings.Contains(out, "failed to open store") {
		t.Errorf("unreachable database: code %d, %q", code, out)
	}
	if d := time.Since(start); d > wrapupSignalTimeout {
		t.Errorf("unreachable database took %s", d)
	}
	if code, _ := run(nil, "bogus"); code != 1 {
		t.Errorf("unknown subcommand: code %d", code)
	}
	if code, _ := run(nil); code != 1 {
		t.Errorf("no subcommand: code %d", code)
	}
}

func TestWrapupSignalWritesAndPublishes(t *testing.T) {
	dsn := os.Getenv("ARTEX_TEST_PG")
	if dsn == "" {
		t.Skip("ARTEX_TEST_PG not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	taskID, expID, err := s.CreateEngagement(ctx, "wrapup-cli goal", "wrapup-cli description")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := config.SaveEngagement(dir, config.EngagementConfig{TaskID: taskID, ExplorationID: expID}); err != nil {
		t.Fatal(err)
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN "+store.ChangeChannel); err != nil {
		t.Fatal(err)
	}

	env := func(k string) string {
		if k == "ARTEX_PG" {
			return dsn
		}
		return ""
	}
	resets := time.Now().Add(2 * time.Hour).Unix()
	var stderr bytes.Buffer
	code := runWrapup([]string{"signal", "--data", dir, "--window", "five_hour", "--used-percentage", "93",
		"--resets-at", strconv.FormatInt(resets, 10), "--source", "statusline"}, env, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("signal: code %d, stderr %q", code, stderr.String())
	}

	w, err := tools.CurrentWrapup(ctx, s, expID)
	if err != nil {
		t.Fatal(err)
	}
	if w.Level != tools.WrapupSoft || w.Window != tools.WindowFiveHour || w.Source != "statusline" {
		t.Fatalf("state after signal: %+v", w)
	}
	if w.Utilization == nil || *w.Utilization < 0.929 || *w.Utilization > 0.931 {
		t.Errorf("utilization %v, want 0.93", w.Utilization)
	}
	if w.ResetsAt == nil || w.ResetsAt.Unix() != resets || w.ExpiresAt == nil || w.ExpiresAt.Unix() != resets {
		t.Errorf("resets_at %v expires_at %v, want both %d", w.ResetsAt, w.ExpiresAt, resets)
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, 5*time.Second)
	defer waitCancel()
	n, err := conn.WaitForNotification(waitCtx)
	if err != nil {
		t.Fatalf("no change notification: %v", err)
	}
	c, err := store.DecodeChange(n.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if c.Tool != "wrapup_signal" || c.ExplorationID != expID || c.TaskID != taskID || c.Origin == "" {
		t.Errorf("published change %+v", c)
	}

	stderr.Reset()
	if code := runWrapup([]string{"signal", "--data", dir, "--window", "five_hour", "--utilization", "0.2"}, env, &stderr); code != 0 {
		t.Fatalf("clear: code %d, %s", code, stderr.String())
	}
	if w, err := tools.CurrentWrapup(ctx, s, expID); err != nil || w.Active() {
		t.Fatalf("state after a low reading: %+v, %v", w, err)
	}

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	typo, empty := "artex_typo_"+suffix, "artex_empty_"+suffix
	if _, err := s.ExecContext(ctx, `CREATE DATABASE `+empty); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+empty+` WITH (FORCE)`) })
	for _, c := range []struct{ db, want string }{
		{typo, "failed to open store"},
		{empty, "database schema is behind or ahead of this binary"},
	} {
		other := *u
		other.Path = "/" + c.db
		stderr.Reset()
		code := runWrapup([]string{"signal", "--data", dir, "--pg", other.String(), "--window", "five_hour", "--level", "soft"}, env, &stderr)
		if code != 1 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("database %s: code %d, %q; want 1 and %q", c.db, code, stderr.String(), c.want)
		}
	}
	var created bool
	if err := s.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, typo).Scan(&created); err != nil || created {
		t.Errorf("typo'd database created: %v, %v", created, err)
	}
	var tables int
	emptyDSN := *u
	emptyDSN.Path = "/" + empty
	conn2, err := pgx.Connect(ctx, emptyDSN.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close(context.Background())
	if err := conn2.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE schemaname = 'public'`).Scan(&tables); err != nil || tables != 0 {
		t.Errorf("empty database was migrated: %d tables, %v", tables, err)
	}
}
