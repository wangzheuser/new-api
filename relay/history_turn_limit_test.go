package relay

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	appdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/contexttruncate"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/relaynormalize"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHistoryTurnLimitConfiguration(t *testing.T) {
	for _, value := range []string{"0", "1", "10000", "null", `"3"`, "1.5", "1.0", "1e2", "-1", "10001", "18446744073709551616", "true"} {
		t.Run(value, func(t *testing.T) {
			raw := `{"history_turn_limit":` + value + `}`
			valid := value == "0" || value == "1" || value == "10000"
			channel := model.Channel{OtherSettings: raw}
			if valid {
				require.NoError(t, channel.ValidateSettings())
			} else {
				require.Error(t, channel.ValidateSettings())
			}
			var kit dto.ChannelOtherSettings
			err := common.Unmarshal([]byte(raw), &kit)
			if err == nil {
				err = kit.ValidateInputPolicies(raw)
			}
			assert.Equal(t, valid, err == nil)
		})
	}
	var root appdto.ChannelOtherSettings
	require.NoError(t, root.ValidateInputPolicies(`{}`))
	assert.Zero(t, root.HistoryTurnLimit)
	encoded, err := common.Marshal(root)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "history_turn_limit")
	misplaced := `{"history_turn_limit":1}`
	channel := model.Channel{Setting: &misplaced}
	require.ErrorContains(t, channel.ValidateSettings(), "history_turn_limit")
}

func TestHistoryTurnLimitDependencyGroups(t *testing.T) {
	for _, tc := range []struct {
		name, input, want             string
		limit, before, after, removed int
	}{
		{
			"messages",
			`[{"role":"system","content":"rules"},{"role":"developer","content":"dev"},{"role":"user","content":"old"},{"role":"assistant","content":"first"},{"role":"assistant","content":"second"},{"role":"user","content":[{"type":"input_image","image_url":"https://example.invalid/image"},{"type":"input_text","text":"latest"}]}]`,
			`[{"role":"system","content":"rules"},{"role":"developer","content":"dev"},{"role":"user","content":"old"},{"role":"assistant","content":"second"},{"role":"user","content":[{"type":"input_image","image_url":"https://example.invalid/image"},{"type":"input_text","text":"latest"}]}]`,
			1, 2, 1, 1,
		},
		{
			"video-input",
			`[{"role":"user","content":[{"type":"input_video","video_url":{"url":"https://example.invalid/old.mp4"}}]},{"role":"assistant","content":"first"},{"role":"assistant","content":"second"},{ "role" : "user", "content" : [{"type":"input_video","video_url":{"url":"https://example.invalid/latest.mp4"}}] }]`,
			`[{"role":"user","content":[{"type":"input_video","video_url":{"url":"https://example.invalid/old.mp4"}}]},{"role":"assistant","content":"second"},{ "role" : "user", "content" : [{"type":"input_video","video_url":{"url":"https://example.invalid/latest.mp4"}}] }]`,
			1, 2, 1, 1,
		},
		{
			"single-user-tool-phases",
			`[{"role":"user","content":"latest"},{"type":"reasoning","encrypted_content":"old-signature"},{"type":"function_call","call_id":"a","arguments":"{\"role\":\"user\"}"},{"type":"function_call_output","call_id":"a","output":{"role":"user","content":"not a message"}},{"type":"reasoning","encrypted_content":"second-signature"},{"type":"custom_tool_call","call_id":"b","input":"opaque"},{"type":"custom_tool_call_output","call_id":"b","output":"done"},{ "type" : "reasoning", "encrypted_content" : "retained-signature" },{"role":"assistant","content":"answer"}]`,
			`[{"role":"user","content":"latest"},{ "type" : "reasoning", "encrypted_content" : "retained-signature" },{"role":"assistant","content":"answer"}]`,
			2, 6, 2, 6,
		},
		{
			"parallel-and-compaction",
			`[{"role":"user","content":"old"},{"type":"function_call","call_id":"a"},{"type":"function_call","call_id":"b"},{"type":"function_call_output","call_id":"b","output":"B"},{"type":"function_call_output","call_id":"a","output":"A"},{ "type" : "compaction", "encrypted_content" : "opaque" },{"role":"user","content":"latest"},{"role":"assistant","content":"recent"}]`,
			`[{ "type" : "compaction", "encrypted_content" : "opaque" },{"role":"user","content":"latest"},{"role":"assistant","content":"recent"}]`,
			1, 3, 1, 5,
		},
		{
			"outputs-are-not-model-turns",
			`[{"role":"user","content":"latest"},{"type":"custom_tool_call","call_id":"a"},{"type":"custom_tool_call_output","call_id":"a","output":"done"}]`,
			`[{"role":"user","content":"latest"},{"type":"custom_tool_call","call_id":"a"},{"type":"custom_tool_call_output","call_id":"a","output":"done"}]`,
			1, 1, 1, 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"instructions":"keep instructions","model":"MODEL_X","input":` + tc.input + `}`)
			original := string(body)
			got, audit := contexttruncate.TrimResponsesHistory(body, tc.limit)
			assert.JSONEq(t, tc.want, gjson.GetBytes(got, "input").Raw)
			assert.Equal(t, tc.before, audit.Before)
			assert.Equal(t, tc.after, audit.After)
			assert.Equal(t, tc.removed, audit.RemovedItems)
			assert.Equal(t, original, string(body))
			assert.Equal(t, "keep instructions", gjson.GetBytes(got, "instructions").String())
			for _, item := range gjson.GetBytes(got, "input").Array() {
				assert.Contains(t, tc.input, item.Raw, "retained item bytes must be unchanged")
			}
		})
	}
}

func TestHistoryTurnLimitHostedTools(t *testing.T) {
	for _, tc := range []struct{ kind, fields string }{
		{"web_search_call", `"action":{"type":"search","query":"weather"}`},
		{"file_search_call", `"queries":["weather"],"results":[]`},
		{"image_generation_call", `"result":"aW1hZ2U="`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			call := fmt.Sprintf(`{ "type" : "%s", "id" : "hosted_fixture", "status" : "completed", %s, "vendor_meta" : {"exact":9007199254740993} }`, tc.kind, tc.fields)
			body := []byte(`{"input":[{"role":"user","content":"old"},{"type":"reasoning","encrypted_content":"sealed"},` + call + `,{"role":"user","content":"latest"},{"role":"assistant","content":"recent"}]}`)
			got, audit := contexttruncate.TrimResponsesHistory(body, 1)
			assert.JSONEq(t, `[{"role":"user","content":"latest"},{"role":"assistant","content":"recent"}]`, gjson.GetBytes(got, "input").Raw)
			assert.Equal(t, contexttruncate.HistoryTurnLimitAudit{Limit: 1, Before: 3, After: 1, RemovedItems: 3, Reason: "trimmed"}, audit)

			retained := []byte(`{"input":[{"role":"user","content":"old"},{"role":"assistant","content":"old answer"},{"role":"user","content":"latest"},{"type":"reasoning","encrypted_content":"sealed"},` + call + `]}`)
			got, audit = contexttruncate.TrimResponsesHistory(retained, 2)
			assert.Equal(t, "trimmed", audit.Reason)
			assert.Equal(t, 2, audit.After)
			items := gjson.GetBytes(got, "input").Array()
			require.Len(t, items, 3)
			assert.Equal(t, "latest", items[0].Get("content").String())
			assert.Equal(t, `{"type":"reasoning","encrypted_content":"sealed"}`, items[1].Raw)
			assert.Equal(t, call, items[2].Raw, "retained hosted payload must not be reserialized")

			for _, status := range []string{"in_progress", "incomplete", "failed", ""} {
				t.Run(status, func(t *testing.T) {
					pending := strings.Replace(string(body), `"completed"`, fmt.Sprintf("%q", status), 1)
					got, audit := contexttruncate.TrimResponsesHistory([]byte(pending), 1)
					assert.Equal(t, pending, string(got))
					assert.Equal(t, "incomplete_history", audit.Reason)
					assert.Zero(t, audit.RemovedItems)
				})
			}
		})
	}
}

func TestHistoryTurnLimitRetainsOwnersAndBoundaryCounts(t *testing.T) {
	oldAndLatest := `{"input":[{"role":"user","content":"U_old"},{"role":"assistant","content":"A_first"},{"role":"assistant","content":"A_second"},{"role":"user","content":"U_latest"}]}`
	trimmed, audit := contexttruncate.TrimResponsesHistory([]byte(oldAndLatest), 1)
	assert.JSONEq(t, `[{"role":"user","content":"U_old"},{"role":"assistant","content":"A_second"},{"role":"user","content":"U_latest"}]`, gjson.GetBytes(trimmed, "input").Raw)
	assert.Equal(t, 2, audit.Before)
	assert.Equal(t, 1, audit.After)
	assert.Equal(t, 1, audit.RemovedItems)

	toolHistory := `{"input":[{"role":"user","content":"U_old"},{"type":"reasoning","encrypted_content":"r1"},{"type":"function_call","call_id":"a","arguments":"{}"},{"type":"function_call_output","call_id":"a","output":"A1"},{"type":"reasoning","encrypted_content":"r2"},{"type":"function_call","call_id":"b","arguments":"{}"},{"type":"function_call_output","call_id":"b","output":"A2"},{"role":"user","content":"U_latest"}]}`
	trimmed, audit = contexttruncate.TrimResponsesHistory([]byte(toolHistory), 2)
	assert.JSONEq(t, `[{"role":"user","content":"U_old"},{"type":"reasoning","encrypted_content":"r2"},{"type":"function_call","call_id":"b","arguments":"{}"},{"type":"function_call_output","call_id":"b","output":"A2"},{"role":"user","content":"U_latest"}]`, gjson.GetBytes(trimmed, "input").Raw)
	assert.Equal(t, 4, audit.Before)
	assert.Equal(t, 2, audit.After)
	assert.Equal(t, 3, audit.RemovedItems)

	for _, tc := range []struct{ turns, wantAfter, wantRemoved int }{
		{94, 94, 0}, {95, 95, 0}, {96, 95, 1}, {106, 95, 11}, {305, 95, 210},
	} {
		t.Run(fmt.Sprintf("turns=%d", tc.turns), func(t *testing.T) {
			var input strings.Builder
			input.WriteString(`{"input":[{"role":"user","content":"U_old"}`)
			for i := range tc.turns {
				fmt.Fprintf(&input, `,{"role":"assistant","content":"A%d"}`, i)
			}
			input.WriteString(`,{"role":"user","content":"U_latest"}]}`)
			got, result := contexttruncate.TrimResponsesHistory([]byte(input.String()), 95)
			assert.Equal(t, tc.turns, result.Before)
			assert.Equal(t, tc.wantAfter, result.After)
			assert.Equal(t, tc.wantRemoved, result.RemovedItems)
			items := gjson.GetBytes(got, "input").Array()
			require.NotEmpty(t, items)
			assert.Equal(t, "U_old", items[0].Get("content").String())
			assert.Equal(t, "U_latest", items[len(items)-1].Get("content").String())
		})
	}
}

func TestHistoryTurnLimitPriorities(t *testing.T) {
	const first = `{"role":"user","content":[{"type":"input_text","text":"no commits"}]},{"role":"assistant","content":"acknowledged"},`
	const next = `{"role":"user","content":"continue"},`
	const ordinary = `{"role":"assistant","content":"middle"},`
	const step = `{"type":"reasoning","encrypted_content":"sealed"},{"type":"function_call","call_id":"a"},{"type":"function_call_output","call_id":"a","output":"done"},`
	const recent = `{"role":"assistant","content":"recent"},`
	const end = `{"role":"user","content":"now"}`
	const compact = `{"type":"context_compaction","encrypted_content":"opaque"},`
	tail := strings.Repeat(recent, 24) + end
	for _, tc := range []struct {
		name, history, want  string
		limit, before, after int
	}{
		{"keep-task", first + next + strings.Repeat(ordinary, 104) + end, first + next + strings.Repeat(ordinary, 94) + end, 95, 105, 95},
		{"consecutive-inputs", next + next + step + tail, next + next + tail, 24, 26, 24},
		{"tools-first", first + next + ordinary + step + tail, first + next + ordinary + tail, 27, 28, 26},
		{"recent-before-task", first + next + tail, next + tail, 24, 25, 24},
		{"recent-tool-boundary", first + next + ordinary + step + strings.Repeat(recent, 23) + end, first + next + step + strings.Repeat(recent, 23) + end, 26, 27, 26},
		{"reset-anchor", first + compact + next + ordinary + tail, compact + next + ordinary + tail, 25, 26, 25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"input":[` + tc.history + `]}`)
			got, a := contexttruncate.TrimResponsesHistory(body, tc.limit)
			require.Equal(t, "trimmed", a.Reason)
			assert.Equal(t, tc.before, a.Before)
			assert.Equal(t, tc.after, a.After)
			assert.Equal(t, `{"input":[`+tc.want+`]}`, string(got))
			again, b := contexttruncate.TrimResponsesHistory(got, tc.limit)
			assert.Equal(t, got, again)
			assert.Equal(t, "within_limit", b.Reason)
			assert.Equal(t, tc.after, b.Before)
		})
	}
}

func TestHistoryTurnLimitToolSearch(t *testing.T) {
	const prefix = `{ "type":"additional_tools","role":"developer","tools":[{"type":"function","name":"lookup"}] },{"type":"context_compaction","encrypted_content":"sealed"},`
	const user = `{"role":"user","content":"start"},`
	const reply = `{"role":"assistant","content":"ok"},`
	const reason = `{"type":"reasoning","encrypted_content":"keep"},`
	const clientCall = `{"type":"tool_search_call","execution":"client","call_id":"s","arguments":{}},`
	const clientResult = `{"type":"tool_search_output","execution":"client","call_id":"s","status":"completed","tools":[]},`
	const serverCall = `{"type":"tool_search_call","execution":"server","call_id":null,"status":"completed","arguments":{}},`
	const serverResult = `{"type":"tool_search_output","execution":"server","call_id":null,"status":"completed","tools":[]},`
	const end = `{"role":"user","content":"continue"}`
	for _, tc := range []struct{ name, search string }{
		{"client", clientCall + clientResult},
		{"server", serverCall + serverResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixed := prefix + user + reason + tc.search
			body := []byte(`{"input":[` + fixed + strings.Repeat(reply, 104) + end + `]}`)
			got, a := contexttruncate.TrimResponsesHistory(body, 95)
			require.Equal(t, "trimmed", a.Reason)
			assert.Equal(t, 106, a.Before)
			assert.Equal(t, 95, a.After)
			assert.Equal(t, `{"input":[`+fixed+strings.Repeat(reply, 93)+end+`]}`, string(got))
			got, a = contexttruncate.TrimResponsesHistory(body, 1)
			assert.Equal(t, "limit_unreachable", a.Reason)
			assert.Equal(t, body, got)
		})
	}
	for _, tc := range []struct{ name, history string }{
		{"late-tools", user + prefix},
		{"wrong-role", strings.Replace(prefix, "developer", "user", 1)},
		{"bad-compaction", `{"type":"context_compaction","encrypted_content":""},`},
		{"unmatched", clientCall},
		{"orphan", clientResult},
		{"duplicate", clientCall + clientResult + clientResult},
		{"mismatch", clientCall + strings.Replace(clientResult, `"s"`, `"x"`, 1)},
		{"different-kind", clientCall + `{"type":"function_call_output","call_id":"s"},`},
		{"incomplete", clientCall + strings.Replace(clientResult, "completed", "in_progress", 1)},
		{"cross-compaction", clientCall + `{"type":"compaction","encrypted_content":"sealed"},` + clientResult},
		{"server-pending", serverCall + strings.Replace(serverResult, "completed", "in_progress", 1)},
		{"server-gap", serverCall + reply + serverResult},
		{"server-missing", serverCall},
		{"server-orphan", serverResult},
		{"mixed", serverCall + clientResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"input":[` + tc.history + user + reply + reply + end + `]}`)
			got, a := contexttruncate.TrimResponsesHistory(body, 1)
			assert.Equal(t, body, got)
			assert.NotEqual(t, "within_limit", a.Reason)
			assert.Zero(t, a.RemovedItems)
		})
	}
}

func TestHistoryTurnLimitSkipsPreserveBytes(t *testing.T) {
	for _, tc := range []struct{ name, body, reason, detail string }{
		{"previous", `{"previous_response_id":"resp","input":[{"role":"user","content":"latest"},{"role":"assistant","content":"a"},{"role":"assistant","content":"b"}]}`, "incomplete_history", ""},
		{"provider-state-over-unknown", `{"previous_response_id":"resp","input":[{"type":"PRIVATE_TYPE_FIXTURE"}]}`, "incomplete_history", ""},
		{"conversation", `{"conversation":{"id":"conv"},"input":"latest"}`, "incomplete_history", ""},
		{"item-reference", `{"input":[{"type":"item_reference","id":"item"}]}`, "incomplete_history", ""},
		{"unknown", `{"input":[{"role":"assistant","content":"first"},{"type":"PRIVATE_TYPE_FIXTURE"},{"role":"assistant","content":"last"}]}`, "unsupported_input", "item_type"},
		{"unknown-block", `{"input":[{"role":"user","content":[{"type":"future_block"}]}]}`, "unsupported_input", "message_shape"},
		{"bad-reference", `{"input":[{"role":"user","content":"latest"},{"type":"function_call_output","call_id":"missing","output":"x"}]}`, "invalid_tool_reference", ""},
		{"duplicate-call", `{"input":[{"role":"user","content":"latest"},{"type":"function_call","call_id":"a"},{"type":"function_call","call_id":"a"}]}`, "invalid_tool_reference", ""},
		{"mismatched-kind", `{"input":[{"type":"function_call","call_id":"a"},{"type":"custom_tool_call_output","call_id":"a"}]}`, "invalid_tool_reference", ""},
		{"empty-id", `{"input":[{"type":"function_call","call_id":""}]}`, "invalid_tool_reference", ""},
		{"active-tool", `{"input":[{"role":"user","content":"continue"},{"type":"reasoning"},{"type":"function_call","call_id":"f"},{"type":"function_call_output","call_id":"f","output":"result"}]}`, "limit_unreachable", ""},
		{"unreachable", `{"input":[{"type":"function_call","call_id":"a"},{"role":"user","content":"latest"},{"type":"function_call_output","call_id":"a","output":"done"},{"type":"reasoning","encrypted_content":"pinned pending"},{"type":"function_call","call_id":"pending"}]}`, "limit_unreachable", ""},
		{"no-user", `{"input":[{"role":"assistant","content":"a"},{"role":"assistant","content":"b"}]}`, "missing_user_input", ""},
		{"malformed", `{"input":[`, "unsupported_input", "body"},
		{"input-type", `{"input":{}}`, "unsupported_input", "input_type"},
		{"item-shape", `{"input":[42]}`, "unsupported_input", "item_shape"},
		{"stateful-code-interpreter", `{"input":[{"role":"user","content":"old"},{"type":"code_interpreter_call","container_id":"cntr_fixture","status":"completed","code":"x = 1","outputs":[]},{"role":"user","content":"latest"},{"type":"code_interpreter_call","container_id":"cntr_fixture","status":"completed","code":"print(x)","outputs":[]}]}`, "unsupported_input", "item_type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, audit := contexttruncate.TrimResponsesHistory([]byte(tc.body), 1)
			assert.Equal(t, tc.body, string(got))
			assert.Equal(t, tc.reason, audit.Reason)
			assert.Equal(t, tc.detail, audit.SkipDetail)
			if tc.reason == "unsupported_input" {
				assert.True(t, audit.CountIncomplete)
			}
			encoded, err := common.Marshal(audit)
			require.NoError(t, err)
			assert.NotContains(t, string(encoded), "PRIVATE_TYPE_FIXTURE")
			assert.Equal(t, audit.Before, audit.After)
			assert.Zero(t, audit.RemovedItems)
		})
	}
}

func TestHistoryTurnLimitFinalWireHTTP(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	service.InitHttpClient()
	responses, streams := inputPolicyHTTPResponses(73, 9)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				assert.Equal(t, "/v1/responses", r.URL.Path)
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Len(t, gjson.GetBytes(body, "input").Array(), 3)
				assert.Equal(t, "sealed", gjson.GetBytes(body, "input.0.encrypted_content").String())
				assert.Contains(t, string(body), "latest")
				assert.Contains(t, string(body), "final answer")
				assert.NotContains(t, string(body), "discard answer")
				assert.NotContains(t, string(body), "discard_hosted")
				assert.Equal(t, "https://example.invalid/latest.mp4", gjson.GetBytes(body, "input.2.content.1.video_url.url").String())
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, streams[1])
				} else {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, responses[1])
				}
			}))
			defer upstream.Close()
			input := `{"model":"MODEL_X","input":[{"role":"user","content":"original user"}]}`
			var request dto.OpenAIResponsesRequest
			require.NoError(t, common.Unmarshal([]byte(input), &request))
			original, err := common.Marshal(request)
			require.NoError(t, err)
			info := convertedResponsesViaChatTestInfo(upstream.URL, stream)
			info.ChannelOtherSettings.HistoryTurnLimit = 1
			info.ChannelSetting.PassThroughBodyEnabled = true // normalized routes explicitly override passthrough
			info.ChannelRoutePlan.RouteMode = types.ChannelRouteModeNormalized
			info.ChannelRoutePlan.UpstreamRelayFormat = types.RelayFormatOpenAIResponses
			info.ChannelRoutePlan.UpstreamEndpointType = constant.EndpointTypeOpenAIResponse
			info.ChannelRoutePlan.UpstreamRelayMode = relayconstant.RelayModeResponses
			info.ChannelRoutePlan.RequestNormalizer = relaynormalize.RequestNormalizerOpenAIResponsesCompatible
			info.ParamOverride = map[string]any{"input": []any{
				map[string]any{"type": "context_compaction", "encrypted_content": "sealed"},
				map[string]any{"role": "assistant", "content": "discard answer"},
				map[string]any{"role": "assistant", "content": ""},
				map[string]any{"type": "web_search_call", "id": "discard_hosted", "status": "completed", "action": map[string]any{"type": "search", "query": "discard query"}},
				map[string]any{"role": "assistant", "content": "final answer"},
				map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "input_text", "text": "latest"},
					map[string]any{"type": "input_video", "video_url": map[string]any{"url": "https://example.invalid/latest.mp4"}},
				}},
			}}
			gateCalled := false
			info.ValidateInputPolicyBody = func(body []byte) error {
				gateCalled = true
				assert.Len(t, gjson.GetBytes(body, "input").Array(), 3)
				return nil
			}
			engine := gin.New()
			engine.POST("/v1/responses", func(c *gin.Context) {
				adaptor := GetAdaptor(constant.APITypeOpenAI)
				adaptor.Init(info)
				usage, apiErr := executeNativeTextRoute(c, info, adaptor, &request, false)
				require.Nil(t, apiErr)
				require.NotNil(t, usage)
				assert.Equal(t, 73, usage.PromptTokens)
				assert.Equal(t, 9, usage.CompletionTokens)
			})
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(input)))
			assert.Equal(t, http.StatusOK, recorder.Code)
			assert.Contains(t, recorder.Body.String(), "hello")
			assert.Equal(t, 1, calls)
			assert.True(t, gateCalled)
			require.NotNil(t, info.HistoryTurnLimit)
			assert.Equal(t, relaycommon.HistoryTurnLimitAudit{Limit: 1, Before: 3, After: 1, RemovedItems: 2, Reason: "trimmed"}, *info.HistoryTurnLimit)
			require.NotNil(t, info.ProtocolNormalization)
			assert.Equal(t, 1, info.ProtocolNormalization.EmptyAssistantMessagesDropped)
			assert.Nil(t, info.ContextTruncation, "history limits must not activate billing/usage rewriting")
			after, err := common.Marshal(request)
			require.NoError(t, err)
			assert.Equal(t, string(original), string(after))
			other := map[string]any{}
			service.AppendInputPolicyLog(other, info)
			auditJSON, err := common.Marshal(other)
			require.NoError(t, err)
			assert.JSONEq(t, `{"admin_info":{"history_turn_limit":{"limit":1,"before":3,"after":1,"removed_items":2,"reason":"trimmed"}}}`, string(auditJSON))
			info.InitInputPolicyState()
			assert.Nil(t, info.HistoryTurnLimit, "retry must start without prior attempt audit")
		})
	}
}

func TestHistoryTurnLimitResponsesWSCreatePayload(t *testing.T) {
	create, _, err := normalizeResponsesWSTestMessage([]byte(`{"type":"response.create","response":{"model":"gpt-5.1","input":[{"type":"additional_tools","role":"developer","tools":[]},{"role":"user","content":"U_old"},{"role":"assistant","content":"A_old"},{"role":"assistant","content":"A_middle"},{"role":"user","content":"U_latest"}]}}`))
	require.NoError(t, err)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(create.Body)))
	common.SetContextKey(c, constant.ContextKeyOriginalModel, create.Request.Model)
	common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeOpenAI)
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://upstream.example")
	common.SetContextKey(c, constant.ContextKeyChannelKey, "test-key")
	common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{HistoryTurnLimit: 1})
	common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{})
	info := relaycommon.GenRelayInfoResponses(c, &create.Request)
	payload, apiErr := buildResponsesWSCreatePayload(c, info, create.Request, create.Generate, create.StreamID)
	require.Nil(t, apiErr)
	var event struct {
		Input []map[string]any `json:"input"`
	}
	require.NoError(t, common.Unmarshal(payload, &event))
	require.Len(t, event.Input, 4)
	assert.Equal(t, "additional_tools", event.Input[0]["type"])
	assert.Equal(t, "U_old", event.Input[1]["content"])
	assert.Equal(t, "A_middle", event.Input[2]["content"])
	assert.Equal(t, "U_latest", event.Input[3]["content"])
	require.NotNil(t, info.HistoryTurnLimit)
	assert.Equal(t, relaycommon.HistoryTurnLimitAudit{Limit: 1, Before: 2, After: 1, RemovedItems: 1, Reason: "trimmed"}, *info.HistoryTurnLimit)
	if info.ContextTruncation != nil {
		assert.False(t, info.ContextTruncation.Applied)
	}
	storage, err := common.GetBodyStorage(c)
	require.NoError(t, err)
	require.NoError(t, storage.Close())
}

func TestHistoryTurnLimitRetryUsesOriginalRequest(t *testing.T) {
	service.InitHttpClient()
	oldGlobal, oldLog := *model_setting.GetGlobalSettings(), common.LogConsumeEnabled
	model_setting.GetGlobalSettings().PassThroughRequestEnabled = false
	common.LogConsumeEnabled = false
	t.Cleanup(func() {
		*model_setting.GetGlobalSettings() = oldGlobal
		common.LogConsumeEnabled = oldLog
	})
	responses, _ := inputPolicyHTTPResponses(73, 9)
	raw := `{"model":"gpt-4o","input":[{"role":"user","content":"U_old"},{"role":"assistant","content":"A_first"},{"role":"assistant","content":"A_second"},{"role":"assistant","content":"A_third"},{"role":"user","content":"U_latest"}]}`
	for _, limit := range []int{2, 0} {
		t.Run(fmt.Sprintf("retry_limit_%d", limit), func(t *testing.T) {
			captured := make(chan []byte, 2)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/v1/responses", r.URL.Path)
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				captured <- body
				w.Header().Set("Content-Type", "application/json")
				if len(captured) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"error":{"message":"fixture busy","type":"server_error"}}`)
					return
				}
				_, _ = io.WriteString(w, responses[1])
			}))
			defer upstream.Close()
			first := &model.Channel{Id: 123, Type: constant.ChannelTypeOpenAI, Key: "fixture", BaseURL: &upstream.URL,
				OtherSettings: `{"history_turn_limit":1,"context_truncation":{"models":{"gpt-4o":{"mode":"off"}}},"cache_usage_simulation":{"mode":"off"}}`}
			first.SetSetting(appdto.ChannelSettings{ProtocolPolicy: &appdto.ChannelProtocolPolicy{
				Native: map[constant.EndpointType]appdto.ProtocolCapability{constant.EndpointTypeOpenAIResponse: {NonStream: true}},
			}})
			c, info, recorder := channelConfigurationContext(t, first, "/v1/responses", raw, false)
			original, err := common.Marshal(info.Request)
			require.NoError(t, err)
			apiErr := ResponsesHelper(c, info)
			require.NotNil(t, apiErr)
			assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
			require.NotNil(t, info.HistoryTurnLimit)
			assert.Equal(t, relaycommon.HistoryTurnLimitAudit{Limit: 1, Before: 3, After: 1, RemovedItems: 2, Reason: "trimmed"}, *info.HistoryTurnLimit)
			firstAudit := info.HistoryTurnLimit
			second := *first
			second.Id = 124
			second.OtherSettings = fmt.Sprintf(`{"history_turn_limit":%d,"context_truncation":{"models":{"gpt-4o":{"mode":"off"}}},"cache_usage_simulation":{"mode":"off"}}`, limit)
			require.Nil(t, middleware.SetupContextForSelectedChannel(c, &second, "gpt-4o"))
			info.RetryIndex = 1
			require.Nil(t, ResponsesHelper(c, info))
			require.Len(t, captured, 2)
			a, b := <-captured, <-captured
			assert.JSONEq(t, `[{"role":"user","content":"U_old"},{"role":"assistant","content":"A_third"},{"role":"user","content":"U_latest"}]`, gjson.GetBytes(a, "input").Raw)
			if limit == 0 {
				assert.JSONEq(t, gjson.Get(raw, "input").Raw, gjson.GetBytes(b, "input").Raw)
				assert.Nil(t, info.HistoryTurnLimit)
			} else {
				assert.JSONEq(t, `[{"role":"user","content":"U_old"},{"role":"assistant","content":"A_second"},{"role":"assistant","content":"A_third"},{"role":"user","content":"U_latest"}]`, gjson.GetBytes(b, "input").Raw)
				require.NotNil(t, info.HistoryTurnLimit)
				assert.NotSame(t, firstAudit, info.HistoryTurnLimit)
				assert.Equal(t, relaycommon.HistoryTurnLimitAudit{Limit: 2, Before: 3, After: 2, RemovedItems: 1, Reason: "trimmed"}, *info.HistoryTurnLimit)
			}
			after, err := common.Marshal(info.Request)
			require.NoError(t, err)
			assert.Equal(t, original, after)
			assert.Equal(t, int64(73), gjson.GetBytes(recorder.Body.Bytes(), "usage.input_tokens").Int())
			assert.Equal(t, int64(9), gjson.GetBytes(recorder.Body.Bytes(), "usage.output_tokens").Int())
			assert.Equal(t, int64(82), gjson.GetBytes(recorder.Body.Bytes(), "usage.total_tokens").Int())
			require.NotNil(t, info.ContextTruncation)
			assert.False(t, info.ContextTruncation.Applied)
			assert.Nil(t, info.CacheUsageSimulation)
		})
	}
}

func TestHistoryTurnLimitChatViaResponsesAfterOverride(t *testing.T) {
	service.InitHttpClient()
	oldGlobal, oldLog := *model_setting.GetGlobalSettings(), common.LogConsumeEnabled
	model_setting.GetGlobalSettings().PassThroughRequestEnabled = false
	model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy = model_setting.ChatCompletionsToResponsesPolicy{Enabled: true, AllChannels: true, ModelPatterns: []string{".*"}}
	common.LogConsumeEnabled = false
	t.Cleanup(func() {
		*model_setting.GetGlobalSettings() = oldGlobal
		common.LogConsumeEnabled = oldLog
	})
	responses, _ := inputPolicyHTTPResponses(73, 9)
	captured := make(chan []byte, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/responses", r.URL.Path)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		captured <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, responses[1])
	}))
	defer upstream.Close()
	channel := &model.Channel{Id: 123, Type: constant.ChannelTypeOpenAI, Key: "fixture", BaseURL: &upstream.URL,
		OtherSettings: `{"history_turn_limit":1,"context_truncation":{"models":{"gpt-4o":{"mode":"off"}}},"cache_usage_simulation":{"mode":"off"}}`}
	override := `{"messages":[{"role":"user","content":"override owner"},{"role":"assistant","content":"discard first"},{"role":"assistant","content":"discard second"},{"role":"assistant","content":"retained answer"},{"role":"user","content":"override latest"}]}`
	channel.ParamOverride = &override
	raw := `{"model":"gpt-4o","messages":[{"role":"user","content":"original user"}]}`
	c, info, recorder := channelConfigurationContext(t, channel, "/v1/chat/completions", raw, false)
	original, err := common.Marshal(info.Request)
	require.NoError(t, err)
	require.Nil(t, TextHelper(c, info))
	require.Len(t, captured, 1)
	body := <-captured
	items := gjson.GetBytes(body, "input").Array()
	require.Len(t, items, 3)
	assert.Equal(t, []string{"user", "assistant", "user"}, []string{items[0].Get("role").String(), items[1].Get("role").String(), items[2].Get("role").String()})
	assert.Contains(t, items[0].Raw, "override owner")
	assert.Contains(t, items[1].Raw, "retained answer")
	assert.Contains(t, items[2].Raw, "override latest")
	assert.NotContains(t, string(body), "discard")
	assert.NotContains(t, string(body), "original user")
	assert.False(t, gjson.GetBytes(body, "messages").Exists())
	assert.Equal(t, types.RelayFormat(types.RelayFormatOpenAIResponses), info.GetFinalRequestRelayFormat())
	require.NotNil(t, info.HistoryTurnLimit)
	assert.Equal(t, relaycommon.HistoryTurnLimitAudit{Limit: 1, Before: 3, After: 1, RemovedItems: 2, Reason: "trimmed"}, *info.HistoryTurnLimit)
	assert.Equal(t, int64(73), gjson.GetBytes(recorder.Body.Bytes(), "usage.prompt_tokens").Int())
	assert.Equal(t, int64(9), gjson.GetBytes(recorder.Body.Bytes(), "usage.completion_tokens").Int())
	assert.Equal(t, int64(82), gjson.GetBytes(recorder.Body.Bytes(), "usage.total_tokens").Int())
	after, err := common.Marshal(info.Request)
	require.NoError(t, err)
	assert.Equal(t, original, after)
	require.NotNil(t, info.ContextTruncation)
	assert.False(t, info.ContextTruncation.Applied)
	assert.Nil(t, info.CacheUsageSimulation)
}

func TestHistoryTurnLimitWSOverrideKeepsToolFieldsAndProviderState(t *testing.T) {
	oldGlobal := *model_setting.GetGlobalSettings()
	model_setting.GetGlobalSettings().PassThroughRequestEnabled = false
	t.Cleanup(func() { *model_setting.GetGlobalSettings() = oldGlobal })
	input := `[{"role":"system","content":"rules"},{"role":"user","content":"U_old"},{"role":"assistant","content":"A_old"},{"role":"assistant","content":"A_middle"},{"role":"user","content":"U_latest"},{"type":"reasoning","id":"rs_keep","encrypted_content":"opaque-signature","vendor_meta":{"exact":9007199254740993}},{"type":"function_call","call_id":"a","name":"lookup","arguments":"{\"role\":\"user\",\"n\":9007199254740993}","vendor_flag":false},{"type":"custom_tool_call","call_id":"b","name":"custom","input":"opaque input","vendor_count":9007199254740993},{"type":"custom_tool_call_output","call_id":"b","output":{"role":"user","content":"opaque result","exact":9007199254740993}},{"type":"function_call_output","call_id":"a","output":"done","vendor_meta":{"keep":true}}]`
	for _, state := range []string{"none", "previous_response_id", "conversation"} {
		t.Run(state, func(t *testing.T) {
			channel := &model.Channel{Id: 123, Type: constant.ChannelTypeOpenAI, Key: "fixture",
				OtherSettings: `{"history_turn_limit":3,"context_truncation":{"models":{"gpt-4o":{"mode":"off"}}},"cache_usage_simulation":{"mode":"off"}}`}
			channel.SetSetting(appdto.ChannelSettings{})
			override := `{"operations":[{"mode":"set","path":"input.4.content","value":"override latest"},{"mode":"set","path":"instructions","value":"override rules"}]}`
			if state == "previous_response_id" {
				override = strings.TrimSuffix(override, "]}") + `,{"mode":"set","path":"previous_response_id","value":"resp_fixture"}]}`
			} else if state == "conversation" {
				override = strings.TrimSuffix(override, "]}") + `,{"mode":"set","path":"conversation","value":{"id":"conv_fixture"}}]}`
			}
			channel.ParamOverride = &override
			raw := `{"model":"gpt-4o","instructions":"original rules","input":` + input + `}`
			c, info, _ := channelConfigurationContext(t, channel, "/v1/responses", raw, false)
			request, ok := info.Request.(*dto.OpenAIResponsesRequest)
			require.True(t, ok)
			original, err := common.Marshal(request)
			require.NoError(t, err)
			payload, apiErr := buildResponsesWSCreatePayload(c, info, *request, common.RawMessage("false"), "fixture-stream")
			require.Nil(t, apiErr)
			assert.Equal(t, "response.create", gjson.GetBytes(payload, "type").String())
			assert.Equal(t, "fixture-stream", gjson.GetBytes(payload, "stream_id").String())
			assert.Equal(t, "false", gjson.GetBytes(payload, "generate").Raw)
			assert.Equal(t, "override rules", gjson.GetBytes(payload, "instructions").String())
			items := gjson.GetBytes(payload, "input").Array()
			require.NotNil(t, info.HistoryTurnLimit)
			if state == "none" {
				require.Len(t, items, 7)
				assert.Equal(t, "override latest", items[1].Get("content").String())
				assert.NotContains(t, string(payload), "A_old")
				assert.NotContains(t, string(payload), "A_middle")
				assert.Equal(t, relaycommon.HistoryTurnLimitAudit{Limit: 3, Before: 5, After: 3, RemovedItems: 3, Reason: "trimmed"}, *info.HistoryTurnLimit)
			} else {
				require.Len(t, items, 10)
				assert.Equal(t, "override latest", items[4].Get("content").String())
				assert.Equal(t, relaycommon.HistoryTurnLimitAudit{Limit: 3, Before: 5, After: 5, Reason: "incomplete_history"}, *info.HistoryTurnLimit)
				if state == "previous_response_id" {
					assert.Equal(t, "resp_fixture", gjson.GetBytes(payload, state).String())
				} else {
					assert.Equal(t, "conv_fixture", gjson.GetBytes(payload, "conversation.id").String())
				}
			}
			for _, retained := range gjson.Parse(input).Array()[5:] {
				assert.Contains(t, string(payload), retained.Raw, "retained native item fields, exact numbers and opaque payloads must survive")
			}
			assert.Equal(t, "rules", items[0].Get("content").String())
			after, err := common.Marshal(request)
			require.NoError(t, err)
			assert.Equal(t, original, after)
			require.NotNil(t, info.ContextTruncation)
			assert.False(t, info.ContextTruncation.Applied)
			assert.Nil(t, info.CacheUsageSimulation)
			storage, err := common.GetBodyStorage(c)
			require.NoError(t, err)
			require.NoError(t, storage.Close())
		})
	}
}

type historyTurnLimitStreamingReader struct {
	common.ReplayableBody
	reads int
}

func (r *historyTurnLimitStreamingReader) Read(p []byte) (int, error) {
	r.reads++
	return r.ReplayableBody.Read(p)
}

type historyTurnLimitStreamingAdaptor struct {
	relaychannel.Adaptor
	beforeSend func()
}

func (a historyTurnLimitStreamingAdaptor) SetupRequestHeader(c *gin.Context, headers *http.Header, info *relaycommon.RelayInfo) error {
	a.beforeSend()
	return a.Adaptor.SetupRequestHeader(c, headers, info)
}

func TestHistoryTurnLimitSkipsKeepStreamingBodies(t *testing.T) {
	service.InitHttpClient()
	for _, tc := range []struct {
		name, reason string
		mode         int
		format       types.RelayFormat
		pass         bool
	}{
		{"chat", "unsupported_endpoint", relayconstant.RelayModeChatCompletions, types.RelayFormatOpenAI, false},
		{"passthrough", "pass_through", relayconstant.RelayModeResponses, types.RelayFormatOpenAIResponses, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := []byte(`{"input":[{"role":"assistant","content":"old"},{"role":"assistant","content":"recent"},{"role":"user","content":"latest"}]}`)
			var received []byte
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var err error
				received, err = io.ReadAll(r.Body)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer upstream.Close()
			storage, err := common.CreateBodyStorage(payload)
			require.NoError(t, err)
			defer storage.Close()
			body := &historyTurnLimitStreamingReader{ReplayableBody: common.NewReplayableBodyReader(storage)}
			info := convertedResponsesViaChatTestInfo(upstream.URL, false)
			info.ChannelRoutePlan = nil
			info.RelayMode = tc.mode
			if tc.mode == relayconstant.RelayModeChatCompletions {
				info.RequestURLPath = "/v1/chat/completions"
			}
			info.FinalRequestRelayFormat = tc.format
			info.ChannelSetting.PassThroughBodyEnabled = tc.pass
			info.ChannelOtherSettings.HistoryTurnLimit = 1
			adaptor := GetAdaptor(constant.APITypeOpenAI)
			adaptor.Init(info)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			wrapped := historyTurnLimitStreamingAdaptor{Adaptor: adaptor, beforeSend: func() {
				assert.Zero(t, body.reads, "skip must preserve streaming storage until HTTP transport reads it")
			}}
			response, err := relaychannel.DoApiRequest(wrapped, c, info, body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			assert.Equal(t, payload, received)
			require.NotNil(t, info.HistoryTurnLimit)
			assert.Equal(t, tc.reason, info.HistoryTurnLimit.Reason)
		})
	}
}

func TestHistoryTurnLimitScopeAndPassthrough(t *testing.T) {
	body := []byte(`{"input":[{"role":"assistant","content":"a"},{"role":"assistant","content":"b"},{"role":"user","content":"latest"}]}`)
	for _, tc := range []struct {
		name, path, reason string
		format             types.RelayFormat
		limit              int
		pass               bool
	}{
		{"disabled", "/v1/responses", "", types.RelayFormatOpenAIResponses, 0, false},
		{"compact", "/v1/responses/compact", "compact_endpoint", types.RelayFormatOpenAIResponses, 1, false},
		{"chat", "/v1/chat/completions", "unsupported_endpoint", types.RelayFormatOpenAI, 1, false},
		{"wrong-final-format", "/v1/responses", "unsupported_format", types.RelayFormatClaude, 1, false},
		{"passthrough", "/v1/responses", "pass_through", types.RelayFormatOpenAIResponses, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := convertedResponsesViaChatTestInfo("http://127.0.0.1", false)
			info.ChannelRoutePlan = nil
			info.FinalRequestRelayFormat = tc.format
			info.ChannelSetting.PassThroughBodyEnabled = tc.pass
			info.ChannelOtherSettings.HistoryTurnLimit = tc.limit
			assert.Equal(t, string(body), string(info.ApplyHistoryTurnLimit(body, "https://example.invalid"+tc.path)))
			if tc.limit == 0 {
				assert.Nil(t, info.HistoryTurnLimit)
			} else {
				require.NotNil(t, info.HistoryTurnLimit)
				assert.Equal(t, tc.reason, info.HistoryTurnLimit.Reason)
				assert.Equal(t, tc.limit, info.HistoryTurnLimit.Limit)
			}
		})
	}
}
