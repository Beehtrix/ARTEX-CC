export type ConversationStatus = 'idle' | 'running' | 'error' | 'limited' | 'held'

export interface ChatRateWindow {
  utilization: number
  resets_at?: number
  status?: string
}

export interface ChatRateLimit {
  status: 'allowed' | 'allowed_warning' | 'rejected' | string
  rate_limit_type?: string
  utilization?: number
  resets_at?: number
  windows?: Record<string, ChatRateWindow>
}

export interface ChatHealth {
  requested_model?: string
  model?: string
  model_mismatch?: boolean
  rate_limit?: ChatRateLimit
  api_retries?: number
  last_retry_error?: string
  terminal_reason?: string
  api_error?: string
  error_results?: number
  refusal?: string
}

export interface Conversation {
  id: string
  title: string
  model?: string
  agent?: string
  system_prompt?: string
  session_id?: string
  status: ConversationStatus
  health?: ChatHealth
  created_at: string
  updated_at: string
}

export type ChatEventKind =
  | 'user'
  | 'text'
  | 'thinking'
  | 'tool_use'
  | 'tool_result'
  | 'result'
  | 'error'
  | 'rate_limit'
  | 'api_retry'
  | 'wrapup_hold'
  | 'approval'

export interface ChatUsage {
  input_tokens: number
  output_tokens: number
  cache_read_tokens?: number
  cache_creation_tokens?: number
  cost_usd?: number
  duration_ms?: number
  num_turns?: number
}

export interface ChatWrapupHold {
  level: 'soft' | 'hard'
  window: string
  reason: string
  utilization?: number
  resets_at?: string
}

export interface ChatApproval {
  id: string
  tool_name: string
  input?: Record<string, unknown>
  rule: string
  risk?: { score: number; level: 'low' | 'medium' | 'high'; reasons?: string[] }
}

export interface ChatEvent {
  seq: number
  kind: ChatEventKind
  text?: string
  tool_name?: string
  tool_id?: string
  input?: Record<string, unknown>
  is_error?: boolean
  usage?: ChatUsage
  parent_tool_use_id?: string
  rate_limit?: ChatRateLimit
  terminal_reason?: string
  api_error?: string
  api_error_status?: number
  api_error_type?: string
  wrapup?: ChatWrapupHold
  approval?: ChatApproval
  time: string
}

export interface SendMessageRequest {
  message: string
}

export interface CreateConversationRequest {
  title?: string
  model?: string
  agent?: string
  system_prompt?: string
}

export interface UpdateConversationRequest {
  title?: string
  model?: string
  agent?: string
}