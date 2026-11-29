package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

const maxWrapupBody = 4 << 10

const eventWrapupChanged = "wrapup_changed"

type wrapupResponse struct {
	*tools.Wrapup
	Automatic bool     `json:"automatic"`
	Checklist []string `json:"checklist,omitempty"`
	// Decided is set when the operator already chose to wrap up this
	// episode, so the web UI need not ask before sending.
	Decided bool `json:"decided,omitempty"`
}

func (a *API) newWrapupResponse(w *tools.Wrapup) wrapupResponse {
	out := wrapupResponse{Wrapup: w, Automatic: tools.WrapupAutomatic}
	if w.Active() {
		out.Checklist = tools.WrapupChecklist
		if r, ok := a.runner.(*Runner); ok {
			out.Decided = r.WrapupDecided()
		}
	}
	return out
}

func (a *API) registerWrapupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/wrapup", a.handleGetWrapup)
	mux.HandleFunc("POST /api/wrapup", a.handleSetWrapup)
	mux.HandleFunc("POST /api/wrapup/decision", a.handleWrapupDecision)
}

func (a *API) handleGetWrapup(w http.ResponseWriter, r *http.Request) {
	state, err := tools.CurrentWrapup(r.Context(), a.store, a.explorationID)
	if err != nil {
		slog.Error("get wrap-up", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, a.newWrapupResponse(state))
}

// handleSetWrapup sets the engagement's wrap-up as a manual request, or
// clears it with level none.
func (a *API) handleSetWrapup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Level  string `json:"level"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxWrapupBody)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	state, err := tools.SignalWrapup(r.Context(), a.store, a.explorationID, tools.WrapupSignal{
		Level: body.Level, Reason: body.Reason, Source: tools.OriginWebUI, Window: tools.WindowManual,
	})
	if errors.Is(err, tools.ErrInvalidWrapup) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		slog.Error("set wrap-up", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if a.wrapupChanged != nil {
		a.wrapupChanged()
	}
	a.Broadcast(eventWrapupChanged, map[string]any{"level": state.Level})
	writeJSON(w, http.StatusOK, a.newWrapupResponse(state))
}

// handleWrapupDecision applies the operator's choice for conversations the
// runner held at the start of a session over a wrap-up threshold.
func (a *API) handleWrapupDecision(w http.ResponseWriter, r *http.Request) {
	runner, ok := a.runner.(*Runner)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "the web UI runner is not available")
		return
	}
	var body struct {
		Decision string `json:"decision"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxWrapupBody)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	state, err := runner.DecideWrapup(r.Context(), body.Decision)
	switch {
	case errors.Is(err, tools.ErrInvalidWrapup):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, errWrapupByHand):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		slog.Error("wrap-up decision", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	a.Broadcast(eventWrapupChanged, map[string]any{"level": state.Level})
	writeJSON(w, http.StatusOK, a.newWrapupResponse(state))
}
