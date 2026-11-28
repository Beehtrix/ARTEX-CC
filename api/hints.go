package api

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

func (a *API) registerHintsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/hints", a.handleListHints)
	mux.HandleFunc("POST /api/hints", a.handleAddHint)
	mux.HandleFunc("POST /api/hints/{id}/reactivate", a.handleReactivateHint)
}

func (a *API) handleListHints(w http.ResponseWriter, r *http.Request) {
	hints, err := a.store.ListNodes(r.Context(), a.explorationID, tools.KindHint, 0)
	if err != nil {
		slog.Error("list hints", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if hints == nil {
		hints = []tools.Node{}
	}
	writeJSON(w, http.StatusOK, hints)
}

func (a *API) handleAddHint(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text      string `json:"text"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if body.Text == "" {
		writeError(w, http.StatusBadRequest, "text is required")
		return
	}
	id, err := tools.AddHint(r.Context(), a.store, a.explorationID, body.Text, body.ExpiresAt, "web-ui", nil)
	if errors.Is(err, tools.ErrInvalidHint) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		slog.Error("add hint", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	a.Broadcast("node_added", map[string]any{"id": id, "kind": "hint", "label": body.Text})
	writeJSON(w, http.StatusOK, map[string]any{"id": id})
}

func (a *API) handleReactivateHint(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid hint id")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeBody(r, &body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	reason := strings.TrimSpace(body.Reason)
	if utf8.RuneCountInString(reason) > tools.MaxHintNote {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("reason is longer than %d characters", tools.MaxHintNote))
		return
	}
	err := a.store.ReactivateHint(r.Context(), a.explorationID, id, "web-ui", reason)
	switch {
	case errors.Is(err, tools.ErrNodeNotFound), errors.Is(err, tools.ErrNotHint):
		writeError(w, http.StatusNotFound, "hint not found")
		return
	case errors.Is(err, tools.ErrHintActive):
		writeError(w, http.StatusConflict, "hint is already active")
		return
	case err != nil:
		slog.Error("reactivate hint", "hint", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	a.Broadcast(eventGraphChanged, map[string]any{"action": "reactivate_hint", "node_id": id})
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "state": tools.StateHintActive})
}
