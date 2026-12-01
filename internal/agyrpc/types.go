package agyrpc

import "encoding/json"

type InitializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
	ClientInfo         ClientInfo         `json:"clientInfo"`
}

type ClientCapabilities struct{}

type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type InitializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AgentInfo         AgentInfo         `json:"agentInfo"`
	AuthMethods       []AuthMethod      `json:"authMethods,omitempty"`
}

type AgentCapabilities struct {
	LoadSession         bool                `json:"loadSession"`
	PromptCapabilities  PromptCapabilities  `json:"promptCapabilities"`
	SessionCapabilities SessionCapabilities `json:"sessionCapabilities"`
}

type PromptCapabilities struct {
	Image           bool `json:"image"`
	Audio           bool `json:"audio"`
	EmbeddedContext bool `json:"embeddedContext"`
}

type SessionCapabilities struct {
	Resume                map[string]any `json:"resume,omitempty"`
	Close                 map[string]any `json:"close,omitempty"`
	Load                  map[string]any `json:"load,omitempty"`
	List                  map[string]any `json:"list,omitempty"`
	AdditionalDirectories map[string]any `json:"additionalDirectories,omitempty"`
}

type AgentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type AuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type SessionNewParams struct {
	CWD                   string   `json:"cwd"`
	MCPServers            []any    `json:"mcpServers"`
	AdditionalDirectories []string `json:"additionalDirectories,omitempty"`
}

type SessionNewResult struct {
	SessionID     string         `json:"sessionId"`
	Models        *ModelsState   `json:"models,omitempty"`
	Modes         *ModesState    `json:"modes,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
	Meta          *SessionMeta   `json:"_meta,omitempty"`
}

type SessionMeta struct {
	Antigravity *AntigravityMeta `json:"antigravity,omitempty"`
}

type AntigravityMeta struct {
	Tier *TierInfo `json:"tier,omitempty"`
}

type TierInfo struct {
	ID         string `json:"id,omitempty"`
	Name       string `json:"name,omitempty"`
	UpgradeURI string `json:"upgradeUri,omitempty"`
}

type ModelsState struct {
	AvailableModels []ModelInfo `json:"availableModels,omitempty"`
	CurrentModelID  string      `json:"currentModelId,omitempty"`
}

type ModelInfo struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type ModesState struct {
	CurrentModeID  string     `json:"currentModeId,omitempty"`
	AvailableModes []ModeInfo `json:"availableModes,omitempty"`
}

type ModeInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type ConfigOption struct {
	ID           string              `json:"id"`
	Name         string              `json:"name,omitempty"`
	Category     string              `json:"category,omitempty"`
	Type         string              `json:"type,omitempty"`
	CurrentValue string              `json:"currentValue,omitempty"`
	Options      []ConfigOptionValue `json:"options,omitempty"`
}

type ConfigOptionValue struct {
	Value       string `json:"value"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type SessionListParams struct {
	CWD    string `json:"cwd,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type SessionListResult struct {
	Sessions   []SessionSummary `json:"sessions,omitempty"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

type SessionSummary struct {
	SessionID string `json:"sessionId"`
	CWD       string `json:"cwd,omitempty"`
	Title     string `json:"title,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

type SessionLoadParams struct {
	SessionID  string `json:"sessionId"`
	CWD        string `json:"cwd"`
	MCPServers []any  `json:"mcpServers"`
}

type SessionLoadResult struct {
	Models        *ModelsState   `json:"models,omitempty"`
	Modes         *ModesState    `json:"modes,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
	Meta          *SessionMeta   `json:"_meta,omitempty"`
}

type SessionResumeParams struct {
	SessionID  string `json:"sessionId"`
	CWD        string `json:"cwd"`
	MCPServers []any  `json:"mcpServers"`
}

type SessionResumeResult struct {
	Models        *ModelsState   `json:"models,omitempty"`
	Modes         *ModesState    `json:"modes,omitempty"`
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
	Meta          *SessionMeta   `json:"_meta,omitempty"`
}

type SessionCloseParams struct {
	SessionID string `json:"sessionId"`
}

type SessionCancelParams struct {
	SessionID string `json:"sessionId"`
}

type SessionSetConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

type SessionSetConfigOptionResult struct {
	ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
}

type SessionSetModeParams struct {
	SessionID string `json:"sessionId"`
	ModeID    string `json:"modeId"`
}

type ContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type SessionPromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

type PromptUsage struct {
	InputTokens       int64 `json:"inputTokens,omitempty"`
	OutputTokens      int64 `json:"outputTokens,omitempty"`
	CachedReadTokens  int64 `json:"cachedReadTokens,omitempty"`
	CachedWriteTokens int64 `json:"cachedWriteTokens,omitempty"`
	ThoughtTokens     int64 `json:"thoughtTokens,omitempty"`
	TotalTokens       int64 `json:"totalTokens,omitempty"`
}

type SessionPromptResult struct {
	StopReason string       `json:"stopReason,omitempty"`
	Usage      *PromptUsage `json:"usage,omitempty"`
}

type SessionUpdateParams struct {
	SessionID string        `json:"sessionId"`
	Update    SessionUpdate `json:"update"`
}

type SessionUpdate struct {
	SessionUpdate     string             `json:"sessionUpdate"`
	Content           json.RawMessage    `json:"content,omitempty"`
	ToolCallID        string             `json:"toolCallId,omitempty"`
	Name              string             `json:"name,omitempty"`
	Title             string             `json:"title,omitempty"`
	Kind              string             `json:"kind,omitempty"`
	Status            string             `json:"status,omitempty"`
	Args              json.RawMessage    `json:"args,omitempty"`
	RawInput          json.RawMessage    `json:"rawInput,omitempty"`
	RawOutput         json.RawMessage    `json:"rawOutput,omitempty"`
	Used              int64              `json:"used,omitempty"`
	Size              int64              `json:"size,omitempty"`
	CurrentModeID     string             `json:"currentModeId,omitempty"`
	ConfigOptions     []ConfigOption     `json:"configOptions,omitempty"`
	AvailableCommands []AvailableCommand `json:"availableCommands,omitempty"`
	Entries           []PlanEntry        `json:"entries,omitempty"`
}

type UpdateTextContent struct {
	Type string `json:"type,omitempty"`
	Text string `json:"text,omitempty"`
}

func (u SessionUpdate) TextContent() string {
	if len(u.Content) == 0 {
		return ""
	}
	var single UpdateTextContent
	if err := json.Unmarshal(u.Content, &single); err == nil && single.Text != "" {
		return single.Text
	}
	var list []UpdateTextContent
	if err := json.Unmarshal(u.Content, &list); err == nil {
		out := ""
		for _, item := range list {
			out += item.Text
		}
		return out
	}
	return ""
}

type AvailableCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority,omitempty"`
	Status   string `json:"status,omitempty"`
}

type PermissionRequestParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  SessionUpdate      `json:"toolCall"`
	Options   []PermissionOption `json:"options,omitempty"`
}

type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name,omitempty"`
	Kind     string `json:"kind,omitempty"`
}

type PermissionResponse struct {
	Outcome PermissionOutcome `json:"outcome"`
}

type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

type AskQuestionInput struct {
	Questions []AskQuestionItem `json:"questions"`
}

type AskQuestionItem struct {
	Question      string   `json:"question"`
	Options       []string `json:"options,omitempty"`
	IsMultiSelect bool     `json:"is_multi_select,omitempty"`
}

func ParseAskQuestionInput(rawArgs, rawInput json.RawMessage) (AskQuestionInput, bool) {
	for _, candidate := range []json.RawMessage{rawArgs, rawInput} {
		if len(candidate) == 0 {
			continue
		}
		var parsed AskQuestionInput
		if err := json.Unmarshal(candidate, &parsed); err == nil && len(parsed.Questions) > 0 {
			return parsed, true
		}
	}
	return AskQuestionInput{}, false
}
