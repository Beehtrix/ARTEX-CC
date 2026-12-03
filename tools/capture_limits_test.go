package tools

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type captureResult struct {
	EvidenceID string `json:"evidence_id"`
	ExitCode   int    `json:"exit_code"`
	Preview    string `json:"output_preview"`
	TimedOut   bool   `json:"timed_out"`
	Truncated  bool   `json:"truncated"`
}

// setCaptureLimits shortens the capture timeout and output cap for one
// test. Tests that call it must not be parallel.
func setCaptureLimits(t *testing.T, timeout time.Duration, maxBytes int) {
	t.Helper()
	oldTimeout, oldMax := commandTimeout, maxCaptureBytes
	commandTimeout, maxCaptureBytes = timeout, maxBytes
	t.Cleanup(func() { commandTimeout, maxCaptureBytes = oldTimeout, oldMax })
}

func runCapture(t *testing.T, ec ExecConfig, command string) (captureResult, string) {
	t.Helper()
	es := newEvidenceStore(t)
	reg := NewRegistry()
	RegisterEvidenceTools(reg, es, &evidenceMockStore{findingExists: true, inScope: true}, 1, ec, nil)
	tool, _ := reg.Lookup("capture_command_output")
	in, _ := json.Marshal(map[string]any{"finding_id": 1, "command": command})
	r, err := tool.Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if r.IsError {
		t.Fatalf("capture failed: %s", r.Content)
	}
	var res captureResult
	if err := json.Unmarshal([]byte(r.Content), &res); err != nil {
		t.Fatal(err)
	}
	rc, err := es.Read(context.Background(), res.EvidenceID)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(b)
}

func TestCappedOutput(t *testing.T) {
	t.Parallel()
	full := 0
	c := &cappedOutput{limit: 10, full: func() { full++ }}
	for _, s := range []string{"12345", "678901234", "more"} {
		if n, err := c.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatalf("Write(%q) = %d, %v", s, n, err)
		}
	}
	if got := string(c.buf); got != "1234567890" {
		t.Errorf("kept %q, want the first 10 bytes", got)
	}
	if !c.truncated || full != 1 {
		t.Errorf("truncated = %v, full called %d times; want true, once", c.truncated, full)
	}
}

func TestCappedOutputAtLimit(t *testing.T) {
	t.Parallel()
	c := &cappedOutput{limit: 4, full: func() { t.Error("full called for output at the limit") }}
	c.Write([]byte("abcd"))
	if c.truncated || string(c.buf) != "abcd" {
		t.Errorf("got %q truncated=%v, want all of it untruncated", c.buf, c.truncated)
	}
}

func TestCappedOutputCapacity(t *testing.T) {
	t.Parallel()
	c := &cappedOutput{limit: 100000, full: func() {}}
	chunk := make([]byte, 32*1024)
	for range 10 {
		c.Write(chunk)
	}
	if len(c.buf) != 100000 || cap(c.buf) != 100000 || !c.truncated {
		t.Errorf("len %d cap %d truncated %v; want the limit for both, truncated", len(c.buf), cap(c.buf), c.truncated)
	}
}

func TestCaptureCommandOutputTruncates(t *testing.T) {
	setCaptureLimits(t, 20*time.Second, 1000)
	start := time.Now()
	res, ev := runCapture(t, ExecConfig{}, "yes")
	if time.Since(start) > 10*time.Second {
		t.Errorf("the command ran %s; it should be killed once its output passes the cap", time.Since(start))
	}
	if !res.Truncated || res.TimedOut {
		t.Errorf("truncated = %v, timed_out = %v; want true, false", res.Truncated, res.TimedOut)
	}
	header, body, _ := strings.Cut(ev, "\n\n")
	if !strings.Contains(header, "# truncated: killed once its output passed 1000 bytes") {
		t.Errorf("evidence header lacks the truncation marker:\n%s", header)
	}
	if len(body) != 1000 {
		t.Errorf("evidence keeps %d bytes of output, want 1000", len(body))
	}
}

func TestCaptureCommandOutputUnderCap(t *testing.T) {
	setCaptureLimits(t, 20*time.Second, 1000)
	res, ev := runCapture(t, ExecConfig{}, "printf %0999d 0")
	if res.Truncated || strings.Contains(ev, "# truncated") {
		t.Errorf("output under the cap marked truncated: %+v", res)
	}
}

func TestCaptureCommandOutputTimeout(t *testing.T) {
	setCaptureLimits(t, 300*time.Millisecond, 1000)
	res, ev := runCapture(t, ExecConfig{}, "echo partial; sleep 10")
	if !res.TimedOut || res.Truncated {
		t.Errorf("timed_out = %v, truncated = %v; want true, false", res.TimedOut, res.Truncated)
	}
	if res.ExitCode != -1 {
		t.Errorf("exit_code = %d, want -1", res.ExitCode)
	}
	if !strings.Contains(ev, "# timed_out: killed after 300ms\n") || !strings.HasSuffix(ev, "\n\npartial\n") {
		t.Errorf("evidence lacks the timeout marker or the partial output:\n%s", ev)
	}
}

func TestCaptureCommandOutputShutdown(t *testing.T) {
	setCaptureLimits(t, 20*time.Second, 1000)
	old := runningExecs
	runningExecs = newExecTracker()
	t.Cleanup(func() { runningExecs = old })

	es := newEvidenceStore(t)
	reg := NewRegistry()
	RegisterEvidenceTools(reg, es, &evidenceMockStore{findingExists: true, inScope: true}, 1, ExecConfig{}, nil)
	tool, _ := reg.Lookup("capture_command_output")
	started := filepath.Join(t.TempDir(), "started")
	in, _ := json.Marshal(map[string]any{"finding_id": 1, "command": "touch " + started + "; sleep 10"})

	type out struct {
		r   Result
		err error
	}
	ch := make(chan out, 1)
	go func() {
		r, err := tool.Run(context.Background(), in)
		ch <- out{r, err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopped := time.Now()
	StopExecs()
	if time.Since(stopped) > 5*time.Second {
		t.Errorf("StopExecs took %s", time.Since(stopped))
	}
	got := <-ch
	if got.err != nil || !got.r.IsError || !strings.Contains(got.r.Content, "shutting down") {
		t.Errorf("result = %+v, %v; want a shutting down error", got.r, got.err)
	}
	r, err := tool.Run(context.Background(), in)
	if err != nil || !r.IsError || !strings.Contains(r.Content, "shutting down") {
		t.Errorf("a command after StopExecs ran: %+v, %v", r, err)
	}
}
