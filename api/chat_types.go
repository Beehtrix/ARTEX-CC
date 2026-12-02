package api

import (
	"encoding/json"
	"time"
)

const (
	ChatStatusIdle    = "idle"
	ChatStatusRunning = "running"
	ChatStatusLimited = "limited"
	// ChatStatusHeld is a conversation the runner paused at the start of a
	// session already over a wrap-up threshold, until the operator chooses.
	ChatStatusHeld = "held"
)

const (
	ChatKindUser       = "user"
	ChatKindText       = "text"
	ChatKindThinking   = "thinking"
	ChatKindToolUse    = "tool_use"
	ChatKindToolResult = "tool_result"
	ChatKindResult     = "result"
	ChatKindError      = "error"
	ChatKindRateLimit  = "rate_limit"
	ChatKindAPIRetry   = "api_retry"
	ChatKindWrapupHold = "wrapup_hold"
	ChatKindApproval   = "approval"
)

type Conversation struct {
	ID           string      `json:"id"`
	Title        string      `json:"title"`
	Model        string      `json:"model,omitempty"`
	Agent        string      `json:"agent,omitempty"`
	SystemPrompt string      `json:"system_prompt,omitempty"`
	SessionID    string      `json:"session_id,omitempty"`
	Status       string      `json:"status"`
	Health       *ChatHealth `json:"health,omitempty"`
	// HeldMessage is what the operator sent while the conversation was
	// held over a wrap-up threshold, sent once they proceed.
	HeldMessage string `json:"held_message,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// ChatHealth holds the degraded-agent signals the runner reads from
// claude's stream-json output.
type ChatHealth struct {
	RequestedModel string         `json:"requested_model,omitempty"`
	Model          string         `json:"model,omitempty"`
	ModelMismatch  bool           `json:"model_mismatch,omitempty"`
	RateLimit      *ChatRateLimit `json:"rate_limit,omitempty"`
	APIRetries     int            `json:"api_retries,omitempty"`
	LastRetryError string         `json:"last_retry_error,omitempty"`
	TerminalReason string         `json:"terminal_reason,omitempty"`
	APIError       string         `json:"api_error,omitempty"`
	ErrorResults   int            `json:"error_results,omitempty"`
	Refusal        string         `json:"refusal,omitempty"`
}

type ChatRateLimit struct {
	Status        string                    `json:"status"`
	RateLimitType string                    `json:"rate_limit_type,omitempty"`
	Utilization   *float64                  `json:"utilization,omitempty"`
	ResetsAt      int64                     `json:"resets_at,omitempty"`
	Windows       map[string]ChatRateWindow `json:"windows,omitempty"`
}

type ChatRateWindow struct {
	Utilization float64 `json:"utilization"`
	ResetsAt    int64   `json:"resets_at,omitempty"`
	Status      string  `json:"status,omitempty"`
}

type CreateConversationRequest struct {
	Title        string `json:"title"`
	Model        string `json:"model"`
	Agent        string `json:"agent"`
	SystemPrompt string `json:"system_prompt"`
}

type UpdateConversationRequest struct {
	Title *string `json:"title"`
	Model *string `json:"model"`
	Agent *string `json:"agent"`
}

type SendMessageRequest struct {
	Message string `json:"message"`
}

type ChatUsage struct {
	InputTokens         int     `json:"input_tokens"`
	OutputTokens        int     `json:"output_tokens"`
	CacheReadTokens     int     `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int     `json:"cache_creation_tokens,omitempty"`
	CostUSD             float64 `json:"cost_usd,omitempty"`
	// TurnCostUSD is what this turn added to CostUSD, claude's running
	// total for its process. Events from before it was recorded lack it.
	TurnCostUSD *float64 `json:"turn_cost_usd,omitempty"`
	DurationMS  int64    `json:"duration_ms,omitempty"`
	NumTurns    int      `json:"num_turns,omitempty"`
}

// ChatWrapupHold describes the wrap-up a held conversation is waiting on.
type ChatWrapupHold struct {
	Level       string     `json:"level"`
	Window      string     `json:"window"`
	Reason      string     `json:"reason"`
	Utilization *float64   `json:"utilization,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
}

// ChatApproval is a tool call waiting for the operator's approval.
type ChatApproval struct {
	ID       string          `json:"id"`
	ToolName string          `json:"tool_name"`
	Input    json.RawMessage `json:"input,omitempty"`
	Rule     string          `json:"rule"`
	Risk     *RiskReport     `json:"risk,omitempty"`
}

type ChatEvent struct {
	Seq      int64           `json:"seq"`
	Kind     string          `json:"kind"`
	Text     string          `json:"text,omitempty"`
	ToolName string          `json:"tool_name,omitempty"`
	ToolID   string          `json:"tool_id,omitempty"`
	Input    json.RawMessage `json:"input,omitempty"`
	IsError  bool            `json:"is_error,omitempty"`
	Usage    *ChatUsage      `json:"usage,omitempty"`

	ParentToolUseID string `json:"parent_tool_use_id,omitempty"`

	RateLimit      *ChatRateLimit `json:"rate_limit,omitempty"`
	TerminalReason string         `json:"terminal_reason,omitempty"`
	APIError       string         `json:"api_error,omitempty"`
	APIErrorStatus int            `json:"api_error_status,omitempty"`
	APIErrorType   string         `json:"api_error_type,omitempty"`

	Wrapup   *ChatWrapupHold `json:"wrapup,omitempty"`
	Approval *ChatApproval   `json:"approval,omitempty"`

	Time string `json:"time"`
}
