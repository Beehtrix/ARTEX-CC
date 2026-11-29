package tools

import (
	"context"
	"encoding/json"
	"fmt"
)

func RegisterWrapupTools(reg *Registry, store Store, explorationID int64) {
	reg.Register(makeRequestWrapup(store, explorationID))
	reg.Register(makeClearWrapup(store, explorationID))
}

// wrapupSource names the agent that changed the wrap-up state.
func wrapupSource(ctx context.Context) string {
	if name := IdentityName(ctx); name != "" {
		return "agent " + name
	}
	if id := SessionID(ctx); id != "" {
		return "agent " + OwnerLabel(id)
	}
	return "agent"
}

func wrapupResult(w *Wrapup, err error) (Result, error) {
	if err != nil {
		return errResult(err.Error()), nil
	}
	return jsonResult(w)
}

func makeRequestWrapup(store Store, explorationID int64) Tool {
	return Tool{
		Name:     "request_wrapup",
		Category: CategoryEngagement,
		Description: "Ask every agent on this engagement to wrap up, for example when the operator tells you to stop. " +
			"While wrap-up is set, every ARTEX tool result carries a short wrap-up notice and graph_overview shows a wrapup block with the checklist: " +
			"stop starting work, persist facts, findings and coverage, restore target changes or say why not, complete, cancel or release (with a resume note) each intent you hold, log_activity action wrapup, then stop. " +
			"level soft (default) asks agents to finish; hard also refuses start_intent and add_intent. " +
			fmt.Sprintf("Your request lasts %s unless cleared, and never lowers a wrap-up someone else set; automatic sources do not override it.", AgentWrapupTTL),
		Schema: obj(map[string]any{
			"reason": str(fmt.Sprintf("why the engagement is wrapping up (at most %d characters)", MaxWrapupReason)),
			"level":  enm([]string{WrapupSoft, WrapupHard}, "soft (default) or hard"),
		}, "reason"),
		Run: func(ctx context.Context, in json.RawMessage) (Result, error) {
			var a struct {
				Reason string `json:"reason"`
				Level  string `json:"level"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return errResult("invalid input: " + err.Error()), nil
			}
			if a.Level == "" {
				a.Level = WrapupSoft
			}
			if a.Level == WrapupNone {
				return errResult("level must be soft or hard; call clear_wrapup to end a wrap-up"), nil
			}
			return wrapupResult(SignalWrapup(ctx, store, explorationID, WrapupSignal{
				Level: a.Level, Reason: a.Reason, Source: wrapupSource(ctx), Window: WindowManual, ByAgent: true,
			}))
		},
	}
}

func makeClearWrapup(store Store, explorationID int64) Tool {
	return Tool{
		Name:     "clear_wrapup",
		Category: CategoryEngagement,
		Description: "End a wrap-up an agent requested with request_wrapup, so agents may start work again. Call it only when the operator asks you to. " +
			"Refused while the operator or an automatic source (a usage limit or budget) has the engagement wrapping up; only the operator can clear those.",
		Schema: obj(map[string]any{}),
		Run: func(ctx context.Context, _ json.RawMessage) (Result, error) {
			return wrapupResult(SignalWrapup(ctx, store, explorationID, WrapupSignal{
				Level: WrapupNone, Source: wrapupSource(ctx), Window: WindowManual, ByAgent: true,
			}))
		},
	}
}
