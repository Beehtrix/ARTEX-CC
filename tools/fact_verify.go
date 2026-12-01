package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// FactVerifiedTraffic is the fact payload key bind_fact_traffic sets to the
// recorded exchange that contains the fact's evidence quote. Only the server
// writes it: record_fact builds its payload from named fields.
const FactVerifiedTraffic = "verified_traffic_id"

// minEvidenceQuote is the shortest normalized evidence quote bind_fact_traffic
// accepts, so a fragment such as "200" or "admin" cannot match by chance.
const minEvidenceQuote = 12

func normalizeQuote(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// factVerified reports whether a fact may prove a goal: its evidence quote was
// found in a recorded exchange, or it is operator input whose summary an
// operator's web UI hint contains. why says how to verify it otherwise.
func factVerified(ctx context.Context, store Store, explorationID int64, fact *Node) (ok bool, why string, err error) {
	if id, _ := fact.Payload[FactVerifiedTraffic].(string); id != "" {
		return true, "", nil
	}
	source, _ := fact.Payload["source"].(string)
	if source == "operator_input" {
		summary, _ := fact.Payload["summary"].(string)
		if want := normalizeQuote(summary); want != "" {
			hints, err := store.ListHints(ctx, explorationID)
			if err != nil {
				return false, "", err
			}
			for _, h := range hints {
				if h.Origin != OriginWebUI {
					continue
				}
				if text, _ := h.Payload["text"].(string); strings.Contains(normalizeQuote(text), want) {
					return true, "", nil
				}
			}
		}
		return false, "its summary is not contained in any operator hint from the web UI", nil
	}
	return false, "bind it to the recorded exchange its evidence quotes with bind_fact_traffic, or prove the goal with a finding", nil
}

func makeBindFactTraffic(store Store, exchangeText func(id string) (string, error)) Tool {
	return Tool{
		Name:     "bind_fact_traffic",
		Category: CategoryExploration,
		Description: "Verify a fact against captured traffic so it can prove a goal. " +
			"The server reads the exchange and checks that the fact's evidence line appears in its request or response " +
			"(case and whitespace ignored; decoded body; at least " + fmt.Sprint(minEvidenceQuote) + " characters). " +
			"On a match the fact is marked verified; prove_goal accepts a fact only when it is verified this way, " +
			"or when it is operator_input whose summary an operator hint contains. " +
			"Quote the exchange exactly in record_fact's evidence, then call this with the traffic_search id.",
		Schema: obj(map[string]any{
			"fact_id":    intp("fact node id"),
			"traffic_id": str("exchange id from traffic_search/traffic_get whose request or response contains the fact's evidence"),
		}, "fact_id", "traffic_id"),
		Run: func(ctx context.Context, in json.RawMessage) (Result, error) {
			var a struct {
				FactID    json.RawMessage `json:"fact_id"`
				TrafficID string          `json:"traffic_id"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return errResult("invalid input: " + err.Error()), nil
			}
			factID := pid(a.FactID)
			trafficID := strings.TrimSpace(a.TrafficID)
			if factID <= 0 || trafficID == "" {
				return errResult("fact_id and traffic_id are required"), nil
			}
			node, err := store.NodeDetail(ctx, factID)
			if err != nil || node == nil || node.Kind != KindFact {
				return errResult("fact_id must be a fact node"), nil
			}
			evidence, _ := node.Payload["evidence"].(string)
			quote := normalizeQuote(evidence)
			if len(quote) < minEvidenceQuote {
				return errResult(fmt.Sprintf("fact %d needs an evidence line of at least %d characters quoted from the exchange; record a new fact with one", factID, minEvidenceQuote)), nil
			}
			text, err := exchangeText(trafficID)
			if err != nil {
				return errResult(fmt.Sprintf("traffic %q: %s", trafficID, err.Error())), nil
			}
			if !strings.Contains(normalizeQuote(text), quote) {
				return errResult(fmt.Sprintf("fact %d not verified: its evidence does not appear in exchange %s (bodies stored as blobs are not searched)", factID, trafficID)), nil
			}
			if err := store.UpdateNodeFields(ctx, factID, "", map[string]any{FactVerifiedTraffic: trafficID}); err != nil {
				return errResult("bind_fact_traffic failed: " + err.Error()), nil
			}
			return textResult(fmt.Sprintf("fact %d verified against exchange %s", factID, trafficID)), nil
		},
	}
}
