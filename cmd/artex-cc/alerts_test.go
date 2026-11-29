package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/api"
	"github.com/SREsAreHumanToo/ARTEX-CC/store"
)

type sseEvent struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// subscribeEvents connects to web's SSE stream and returns its events.
func subscribeEvents(t *testing.T, web *api.API) <-chan sseEvent {
	t.Helper()
	srv := httptest.NewServer(web.Handler())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); srv.Close() })
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(resp.Body)
	if !sc.Scan() || sc.Text() != ": connected" {
		t.Fatalf("stream did not connect: %q", sc.Text())
	}
	out := make(chan sseEvent, 8)
	go func() {
		defer resp.Body.Close()
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var ev sseEvent
				if json.Unmarshal([]byte(data), &ev) == nil {
					out <- ev
				}
			}
		}
	}()
	return out
}

func nextEvent(t *testing.T, ch <-chan sseEvent) sseEvent {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
		return sseEvent{}
	}
}

func TestSessionReleasedNotifiesAndPublishes(t *testing.T) {
	web := api.New(nil, nil, 1, 7)
	events := subscribeEvents(t, web)
	var published []store.Change
	relay := alertRelay{
		web:        web,
		origin:     "me",
		engagement: func() (int64, int64) { return 1, 7 },
		publish: func(ctx context.Context, c store.Change) error {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("publish context has no deadline")
			}
			published = append(published, c)
			return nil
		},
	}

	relay.sessionReleased("chat/conv-9/h-0011aabbccdd", 2)

	ev := nextEvent(t, events)
	var got api.ClaimsReleased
	if err := json.Unmarshal(ev.Data, &got); err != nil || ev.Type != api.EventClaimsReleased {
		t.Fatalf("event %s %s", ev.Type, ev.Data)
	}
	want := api.ClaimsReleased{Holder: "chat/conv-9/h-0011aabbccdd", Count: 2, Reason: api.ReleaseSessionEnded, ConversationID: "conv-9"}
	if got != want {
		t.Errorf("alert = %+v, want %+v", got, want)
	}
	if len(published) != 1 {
		t.Fatalf("published %d changes, want 1", len(published))
	}
	c := published[0]
	if c.Origin != "me" || c.TaskID != 1 || c.ExplorationID != 7 || c.Tool != api.EventClaimsReleased {
		t.Errorf("published change %+v", c)
	}
	var env struct {
		Type string             `json:"type"`
		Data api.ClaimsReleased `json:"data"`
	}
	if err := json.Unmarshal(c.Alert, &env); err != nil || env.Type != api.EventClaimsReleased || env.Data != want {
		t.Errorf("published alert %s", c.Alert)
	}
}

func TestSessionReleasedWithoutWebOnlyPublishes(t *testing.T) {
	var published []store.Change
	relay := alertRelay{
		engagement: func() (int64, int64) { return 0, 3 },
		publish: func(_ context.Context, c store.Change) error {
			published = append(published, c)
			return nil
		},
	}
	relay.sessionReleased("h-0011aabbccdd", 1)
	if len(published) != 1 || len(published[0].Alert) == 0 {
		t.Fatalf("published %+v, want one alert", published)
	}
	if strings.Contains(string(published[0].Alert), "conversation_id") {
		t.Errorf("a non-chat holder got a conversation id: %s", published[0].Alert)
	}
}

func TestHandleRemoteChangeRelaysAlerts(t *testing.T) {
	web := api.New(nil, nil, 1, 7)
	events := subscribeEvents(t, web)
	raw, err := api.ClaimsReleased{Holder: "stdio-1", Count: 1, Reason: api.ReleaseSessionEnded}.Alert().Encode()
	if err != nil {
		t.Fatal(err)
	}
	handleRemoteChange(web, store.Change{Tool: api.EventClaimsReleased, Alert: raw})
	if ev := nextEvent(t, events); ev.Type != api.EventClaimsReleased {
		t.Errorf("relayed %s, want %s", ev.Type, api.EventClaimsReleased)
	}
	handleRemoteChange(web, store.Change{Tool: "record_fact"})
	if ev := nextEvent(t, events); ev.Type != "graph_changed" {
		t.Errorf("tool change broadcast %s, want graph_changed", ev.Type)
	}
}

func TestWatchesUnownedOnlyForAnHTTPWebUI(t *testing.T) {
	web := api.New(nil, nil, 1, 7)
	if !watchesUnowned(web, false) {
		t.Error("--web over HTTP should watch")
	}
	if watchesUnowned(web, true) {
		t.Error("--stdio should not watch")
	}
	if watchesUnowned(nil, false) {
		t.Error("serve without --web should not watch")
	}
}
