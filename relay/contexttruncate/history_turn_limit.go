package contexttruncate

import (
	"bytes"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// HistoryTurnLimitAudit contains only attempt-local counts and fixed reason codes.
// Model output items are conservatively counted individually, including parallel calls.
type HistoryTurnLimitAudit struct {
	Limit           int    `json:"limit"`
	Before          int    `json:"before"`
	After           int    `json:"after"`
	RemovedItems    int    `json:"removed_items"`
	Reason          string `json:"reason"`
	SkipDetail      string `json:"skip_detail,omitempty"`
	CountIncomplete bool   `json:"count_incomplete,omitempty"`
}

type historyItem struct {
	end                  int
	pinned, protectGroup bool
	model, tool, answer  bool
	owner                int
}

// TrimResponsesHistory removes whole dependency groups, never rewriting retained items.
// The latest real user input and instruction/compaction items survive independently of tool phases.
func TrimResponsesHistory(body []byte, limit int) ([]byte, HistoryTurnLimitAudit) {
	audit := HistoryTurnLimitAudit{Limit: limit, Reason: "within_limit"}
	if limit <= 0 {
		audit.Reason = "disabled"
		return body, audit
	}
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		audit.Reason, audit.SkipDetail, audit.CountIncomplete = "unsupported_input", "body", true
		return body, audit
	}
	root := gjson.ParseBytes(body)
	input := root.Get("input")
	if !input.IsArray() && input.Type != gjson.String {
		audit.Reason, audit.SkipDetail, audit.CountIncomplete = "unsupported_input", "input_type", true
		return body, audit
	}
	items := input.Array()
	nodes := make([]historyItem, len(items))
	taskStart, lastOutput, boundary := -1, -1, -1
	calls := map[string]int{}
	completed := map[string]bool{}
	pendingUser := false
	latestUser := -1
	previousModel := -1
	reason, skipDetail := "", ""
	for i, item := range items {
		node := &nodes[i]
		node.end, node.owner = i, -1
		if !item.IsObject() {
			reason, skipDetail = "unsupported_input", "item_shape"
			break
		}
		kind, role := item.Get("type").String(), item.Get("role").String()
		call, output := false, false
		switch kind {
		case "", "message":
			if !responsesHistoryMessage(item) {
				reason, skipDetail = "unsupported_input", "message_shape"
				break
			}
			switch role {
			case "system", "developer":
				node.pinned = true
			case "user":
				if pendingUser {
					nodes[latestUser].end = i
					node.owner = latestUser
				}
				latestUser, lastOutput = i, -1
				pendingUser = true
			case "assistant":
				node.model, node.answer = true, true
				if taskStart < 0 && i > 0 && latestUser == i-1 && historyText(items[latestUser]) && historyText(item) {
					taskStart = i
				}
			}
		case "reasoning":
			node.model = true
		case "web_search_call", "file_search_call", "image_generation_call":
			if item.Get("status").String() != "completed" {
				reason = "incomplete_history"
				break
			}
			node.model, node.tool = true, true
		case "additional_tools":
			if i != 0 || role != "developer" || !item.Get("tools").IsArray() {
				reason, skipDetail = "unsupported_input", "tool_prefix"
			}
			node.pinned = true
		case "compaction", "context_compaction":
			if sealed := item.Get("encrypted_content"); kind == "context_compaction" && (sealed.Type != gjson.String || strings.TrimSpace(sealed.Str) == "") {
				reason, skipDetail = "unsupported_input", "compaction_shape"
			}
			node.pinned = true
			boundary, taskStart, previousModel, lastOutput = i, -1, -1, -1
			pendingUser = false
		case "tool_search_call", "tool_search_output":
			// Search results define tools for later calls. Never evict their dependency group.
			node.protectGroup = true
			node.model = kind == "tool_search_call"
			if !node.model && !item.Get("tools").IsArray() {
				reason, skipDetail = "unsupported_input", "tool_search_shape"
				break
			}
			reason = validateHistorySearch(items, i, node.model)
			if item.Get("execution").String() == "client" {
				call, output = node.model, !node.model
			} else if node.model {
				node.end = i + 1
			}
		case "function_call", "custom_tool_call":
			node.model, node.tool, call = true, true, true
		case "function_call_output", "custom_tool_call_output":
			output = true
		case "item_reference":
			reason = "incomplete_history"
		default:
			reason, skipDetail = "unsupported_input", "item_type"
		}
		if reason != "" {
			break
		}
		if node.model {
			lastOutput = -1
			audit.Before++
			if latestUser > boundary {
				node.owner = latestUser
				if pendingUser {
					nodes[latestUser].end = i
					pendingUser = false
				}
			}
			if previousModel >= 0 {
				previousKind := items[previousModel].Get("type").String()
				if previousKind == "reasoning" || ((previousKind == "function_call" || previousKind == "custom_tool_call") && (kind == "function_call" || kind == "custom_tool_call")) {
					nodes[previousModel].end = i
				}
			}
			previousModel = i
		} else if role != "system" && role != "developer" {
			previousModel = -1
		}
		// Only native call/output items have references; arguments and output payloads are opaque.
		if !call && !output {
			continue
		}
		id := item.Get("call_id")
		if id.Type != gjson.String || strings.TrimSpace(id.Str) == "" {
			reason = "invalid_tool_reference"
			break
		}
		if call {
			if _, exists := calls[id.Str]; exists {
				reason = "invalid_tool_reference"
				break
			}
			calls[id.Str] = i
			continue
		}
		start, exists := calls[id.Str]
		if !exists || start < boundary || completed[id.Str] || !matchesHistoryOutput(items[start].Get("type").String(), kind) {
			reason = "invalid_tool_reference"
			break
		}
		completed[id.Str] = true
		nodes[start].end = max(nodes[start].end, i)
		lastOutput = i
	}
	audit.CountIncomplete = reason != ""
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
	nodes[latestUser].pinned = true
	if lastOutput >= 0 {
		nodes[lastOutput].protectGroup = true
	}
	for id, call := range calls {
		if !completed[id] {
			if items[call].Get("type").String() == "tool_search_call" {
				audit.Reason = "incomplete_history"
				return body, audit
			}
			nodes[call].protectGroup = true
		}
	}
	removed, remaining := selectHistoryRemovals(nodes, audit.Before, limit, taskStart)
	if remaining > limit {
		audit.Reason = "limit_unreachable"
		return body, audit
	}
	// Follow ownership backwards once: a retained phase needs every consecutive
	// user input that introduced it, even if its first tool step was removed.
	for i := len(nodes) - 1; i >= 0; i-- {
		if owner := nodes[i].owner; !removed[i] && owner >= 0 {
			removed[owner] = false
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

func validateHistorySearch(items []gjson.Result, i int, call bool) string {
	item := items[i]
	status := item.Get("status")
	switch item.Get("execution").String() {
	case "client":
		if (!call || status.Exists()) && status.String() != "completed" {
			return "incomplete_history"
		}
	case "server":
		// ID-less searches are only unambiguous as adjacent, completed server pairs.
		if status.String() != "completed" || item.Get("call_id").Type != gjson.Null {
			return "incomplete_history"
		}
		peer, kind := i-1, "tool_search_call"
		if call {
			peer, kind = i+1, "tool_search_output"
		}
		if peer < 0 || peer >= len(items) || items[peer].Get("type").String() != kind || items[peer].Get("execution").String() != "server" {
			return "invalid_tool_reference"
		}
	default:
		return "invalid_tool_reference"
	}
	return ""
}

func matchesHistoryOutput(call, output string) bool {
	if call == "tool_search_call" {
		return output == "tool_search_output"
	}
	return output == call+"_output"
}

func historyText(item gjson.Result) bool {
	content := item.Get("content")
	if content.Type == gjson.String {
		return strings.TrimSpace(content.Str) != ""
	}
	for _, block := range content.Array() {
		switch block.Get("type").String() {
		case "input_text", "output_text", "text":
			if text := block.Get("text"); text.Type != gjson.String || strings.TrimSpace(text.Str) == "" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Prefer the last 24 model items, not a hard cut to 24. A group straddling
// the boundary belongs to the recent window in its entirety.
func selectHistoryRemovals(nodes []historyItem, total, limit, taskStart int) ([]bool, int) {
	const (
		toolStep = iota
		ordinary
		task
		recent
	)
	type group struct{ start, end, count int }
	var tiers [recent + 1][]group
	cold := total - min(24, limit)
	for start := 0; start < len(nodes); {
		g := group{start: start, end: start}
		var protected, tool, answer bool
		for i := start; i <= g.end; i++ {
			n := nodes[i]
			g.end = max(g.end, n.end)
			protected = protected || n.protectGroup
			tool = tool || n.tool
			answer = answer || n.answer
			if n.model {
				g.count++
			}
		}
		cold -= g.count
		if !protected && g.count > 0 {
			tier := ordinary
			switch {
			case cold < 0:
				tier = recent
			case start <= taskStart && taskStart <= g.end:
				tier = task
			case tool && !answer:
				tier = toolStep
			}
			tiers[tier] = append(tiers[tier], g)
		}
		start = g.end + 1
	}
	removed := make([]bool, len(nodes))
	for _, groups := range tiers {
		for _, g := range groups {
			if total <= limit {
				return removed, total
			}
			for i := g.start; i <= g.end; i++ {
				removed[i] = !nodes[i].pinned
			}
			total -= g.count
		}
	}
	return removed, total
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
