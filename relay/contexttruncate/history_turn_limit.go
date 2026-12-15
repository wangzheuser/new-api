package contexttruncate

import (
	"bytes"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// HistoryTurnLimitAudit contains only attempt-local counts and fixed reason codes.
// Model output items are conservatively counted individually, including parallel calls.
type HistoryTurnLimitAudit struct {
	Limit        int    `json:"limit"`
	Before       int    `json:"before"`
	After        int    `json:"after"`
	RemovedItems int    `json:"removed_items"`
	Reason       string `json:"reason"`
	SkipDetail   string `json:"skip_detail,omitempty"`
}

// TrimResponsesHistory removes oldest complete dependency groups, never rewriting retained items.
// The latest real user input and instruction/compaction items survive independently of tool phases.
func TrimResponsesHistory(body []byte, limit int) ([]byte, HistoryTurnLimitAudit) {
	audit := HistoryTurnLimitAudit{Limit: limit, Reason: "within_limit"}
	if limit <= 0 {
		audit.Reason = "disabled"
		return body, audit
	}
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		audit.Reason, audit.SkipDetail = "unsupported_input", "body"
		return body, audit
	}
	root := gjson.ParseBytes(body)
	input := root.Get("input")
	if !input.IsArray() && input.Type != gjson.String {
		audit.Reason, audit.SkipDetail = "unsupported_input", "input_type"
		return body, audit
	}
	items := input.Array()
	ends := make([]int, len(items))
	pinned := make([]bool, len(items))
	protectedGroup := make([]bool, len(items))
	owners := make([][]int, len(items))
	units := make([]int, len(items))
	calls := map[string]int{}
	completed := map[string]bool{}
	pendingUsers := []int{}
	currentUser := -1
	latestUser := -1
	previousModel := -1
	reason, skipDetail := "", ""
	for i, item := range items {
		ends[i] = i
		if !item.IsObject() {
			reason, skipDetail = "unsupported_input", "item_shape"
			break
		}
		kind, role := item.Get("type").String(), item.Get("role").String()
		model := false
		switch kind {
		case "", "message":
			if !responsesHistoryMessage(item) {
				reason, skipDetail = "unsupported_input", "message_shape"
				break
			}
			switch role {
			case "system", "developer":
				pinned[i] = true
			case "user":
				latestUser = i
				currentUser = i
				pendingUsers = append(pendingUsers, i)
			case "assistant":
				model = true
			}
		case "reasoning":
			model = true
		case "web_search_call", "file_search_call", "image_generation_call":
			if item.Get("status").String() != "completed" {
				reason = "incomplete_history"
				break
			}
			model = true
		case "compaction":
			pinned[i] = true
		case "function_call", "custom_tool_call":
			model = true
		case "function_call_output", "custom_tool_call_output":
		case "item_reference":
			reason = "incomplete_history"
		default:
			reason, skipDetail = "unsupported_input", "item_type"
		}
		if reason != "" {
			break
		}
		if model {
			units[i] = 1
			audit.Before++
			if len(pendingUsers) > 0 {
				for _, user := range pendingUsers {
					ends[user] = i
					owners[i] = append(owners[i], user)
				}
				pendingUsers = nil
			} else if currentUser >= 0 {
				owners[i] = []int{currentUser}
			}
			if previousModel >= 0 {
				previousKind := items[previousModel].Get("type").String()
				if previousKind == "reasoning" || ((previousKind == "function_call" || previousKind == "custom_tool_call") && (kind == "function_call" || kind == "custom_tool_call")) {
					ends[previousModel] = i
				}
			}
			previousModel = i
		} else if role != "system" && role != "developer" {
			previousModel = -1
		}
		// Only native call/output items have references; arguments and output payloads are opaque.
		if kind != "function_call" && kind != "custom_tool_call" && kind != "function_call_output" && kind != "custom_tool_call_output" {
			continue
		}
		id := item.Get("call_id")
		if id.Type != gjson.String || id.String() == "" {
			reason = "invalid_tool_reference"
			break
		}
		refs, outputs := messageTools(item, "input")
		if len(refs) > 0 {
			if _, exists := calls[id.String()]; exists {
				reason = "invalid_tool_reference"
				break
			}
			calls[id.String()] = i
		}
		if len(outputs) > 0 {
			call, exists := calls[id.String()]
			if !exists || completed[id.String()] || items[call].Get("type").String()+"_output" != kind {
				reason = "invalid_tool_reference"
				break
			}
			completed[id.String()] = true
			ends[call] = max(ends[call], i)
		}
	}
	audit.After = audit.Before
	// Provider-managed histories cannot be proven complete from this request alone.
	for _, key := range []string{"previous_response_id", "conversation"} {
		if v := root.Get(key); v.Exists() && v.Type != gjson.Null && v.Raw != `""` {
			reason = "incomplete_history"
		}
	}
	if reason != "" {
		audit.Reason = reason
		if reason == "unsupported_input" {
			audit.SkipDetail = skipDetail
		}
		return body, audit
	}
	if audit.Before <= limit {
		return body, audit
	}
	if latestUser < 0 {
		audit.Reason = "missing_user_input"
		return body, audit
	}
	pinned[latestUser] = true
	for id, call := range calls {
		if !completed[id] {
			pinned[call] = true
			protectedGroup[call] = true
		}
	}
	removed := make([]bool, len(items))
	remaining := audit.Before
	for start := 0; start < len(items) && remaining > limit; {
		end, protected, count := ends[start], false, 0
		for i := start; i <= end; i++ {
			end = max(end, ends[i])
			protected = protected || protectedGroup[i]
			count += units[i]
		}
		if !protected {
			for i := start; i <= end; i++ {
				removed[i] = !pinned[i]
			}
			remaining -= count
		}
		start = end + 1
	}
	if remaining > limit {
		audit.Reason = "limit_unreachable"
		return body, audit
	}
	for i, modelUnit := range units {
		if modelUnit == 0 || removed[i] {
			continue
		}
		for _, user := range owners[i] {
			removed[user] = false
		}
	}
	removedItems := 0
	for _, isRemoved := range removed {
		if isRemoved {
			removedItems++
		}
	}
	var candidate bytes.Buffer
	candidate.WriteByte('[')
	for i, item := range items {
		if removed[i] {
			continue
		}
		if candidate.Len() > 1 {
			candidate.WriteByte(',')
		}
		candidate.WriteString(item.Raw)
	}
	candidate.WriteByte(']')
	trimmed, err := sjson.SetRawBytes(body, "input", candidate.Bytes())
	if err != nil {
		audit.Reason, audit.SkipDetail = "unsupported_input", "rewrite_input"
		return body, audit
	}
	audit.After, audit.RemovedItems, audit.Reason = remaining, removedItems, "trimmed"
	return trimmed, audit
}

// responsesHistoryMessage accepts only native message envelopes, not arbitrary nested role fields.
func responsesHistoryMessage(item gjson.Result) bool {
	if role := item.Get("role").String(); role != "system" && role != "developer" && role != "user" && role != "assistant" {
		return false
	}
	for _, key := range []string{"tool_calls", "tool_call_id", "function_call", "call_id"} {
		if item.Get(key).Exists() {
			return false
		}
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return true
	}
	if !content.IsArray() || len(content.Array()) == 0 {
		return false
	}
	for _, block := range content.Array() {
		if !block.IsObject() {
			return false
		}
		switch block.Get("type").String() {
		case "input_text", "output_text", "text", "refusal", "input_image", "input_file", "input_audio", "input_video":
		default:
			return false
		}
	}
	return true
}
