package relay

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"io"
)

// rejectedPolicyReserve models insufficient balance at the real pre-send reserve hook.
type rejectedPolicyReserve struct{ reserveCapture }

// Reserve rejects funding without producing any upstream side effect.
func (r *rejectedPolicyReserve) Reserve(int) error {
	return types.NewErrorWithStatusCode(errors.New("insufficient balance"), types.ErrorCodeInsufficientUserQuota, http.StatusForbidden, types.ErrOptionWithSkipRetry())
}

// TestInputPolicyPreSendGates covers counting-off, post-conversion budget, overrides and insufficient quota.
func TestInputPolicyPreSendGates(t *testing.T) {
	service.InitHttpClient()
	oldCount := constant.CountToken
	constant.CountToken = false
	t.Cleanup(func() { constant.CountToken = oldCount })
	for _, scenario := range []string{"trim", "missing-output", "protected", "override", "balance", "final-growth", "pass-through", "unsupported-media"} {
		t.Run(scenario, func(t *testing.T) {
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(200) }))
			defer upstream.Close()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			info := convertedResponsesViaChatTestInfo(upstream.URL, false)
			info.RelayFormat = types.RelayFormatOpenAI
			info.RequestConversionChain = []types.RelayFormat{types.RelayFormatOpenAI}
			info.ChannelRoutePlan = nil
			info.ChannelOtherSettings.ContextTruncation = &dto.ContextTruncationPolicy{Models: map[string]dto.ContextTruncationRule{"MODEL_X": {Mode: "custom", WindowTokens: 256, OutputReserveTokens: common.GetPointer(64)}}}
			request := &dto.GeneralOpenAIRequest{Model: "MODEL_X", MaxTokens: common.GetPointer(uint(64)), Messages: []dto.Message{
				{Role: "user", Content: strings.Repeat("disposable history ", 1000)}, {Role: "assistant", Content: "old"}, {Role: "user", Content: "latest"},
			}}
			if scenario == "missing-output" {
				request.MaxTokens = nil
			}
			if scenario == "protected" {
				request.Messages = request.Messages[:1]
			}
			if scenario == "override" {
				info.ParamOverride = map[string]interface{}{"messages.0.content": "replacement"}
			}
			if scenario == "balance" {
				info.Billing = &rejectedPolicyReserve{}
			}
			if scenario == "unsupported-media" {
				request.Messages[2].Content = []map[string]string{{"type": "input_audio", "data": "audio"}}
			}
			err := prepareTextInputPolicies(c, info, request, scenario == "pass-through")
			switch scenario {
			case "protected", "override", "balance", "unsupported-media":
				require.NotNil(t, err)
				if scenario == "balance" {
					assert.Equal(t, types.ErrorCodeInsufficientUserQuota, err.GetErrorCode())
					assert.Equal(t, http.StatusForbidden, err.StatusCode)
				}
				assert.Equal(t, 0, calls)
				assert.Len(t, request.Messages, map[bool]int{true: 1, false: 3}[scenario == "protected"])
			case "pass-through":
				require.Nil(t, err)
				assert.False(t, info.ContextTruncation.Applied)
				assert.Nil(t, info.ValidateInputPolicyBody)
				assert.Len(t, request.Messages, 3)
			default:
				require.Nil(t, err)
				assert.True(t, info.ContextTruncation.Applied)
				assert.Len(t, request.Messages, 1)
				assert.False(t, constant.CountToken)
				if scenario == "missing-output" {
					assert.Nil(t, request.MaxTokens)
				}
				require.NotNil(t, info.ValidateInputPolicyBody)
				if scenario == "final-growth" {
					request.Messages[0].Content = strings.Repeat("added after preparation ", 1000)
					body, e := common.Marshal(request)
					require.NoError(t, e)
					adaptor := GetAdaptor(constant.APITypeOpenAI)
					adaptor.Init(info)
					_, e = adaptor.DoRequest(c, info, strings.NewReader(string(body)))
					require.ErrorContains(t, e, "final_budget_exceeded")
					assert.Zero(t, calls)
				}
			}
		})
	}
}

// TestInputPolicyAttemptIsolation rebuilds each candidate from the original and preserves random draws.
func TestInputPolicyAttemptIsolation(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	info := convertedResponsesViaChatTestInfo("http://127.0.0.1", false)
	info.ChannelOtherSettings.CacheUsageSimulation = &dto.CacheUsageSimulationPolicy{Mode: "custom"}
	original := &dto.GeneralOpenAIRequest{Model: "MODEL_X", MaxTokens: common.GetPointer(uint(64)), Messages: []dto.Message{{Role: "user", Content: strings.Repeat("history ", 1000)}, {Role: "user", Content: "latest"}}}
	for _, window := range []int{256, 100000} {
		info.ChannelOtherSettings.ContextTruncation = &dto.ContextTruncationPolicy{Models: map[string]dto.ContextTruncationRule{"MODEL_X": {Mode: "custom", WindowTokens: window, OutputReserveTokens: common.GetPointer(64)}}}
		sample := info.CacheUsageSamples
		info.InitInputPolicyState()
		if sample != nil {
			assert.Same(t, sample, info.CacheUsageSamples)
		}
		assert.Nil(t, info.ValidateInputPolicyBody)
		copy, e := copySystemPromptRequest(original)
		require.NoError(t, e)
		require.Nil(t, prepareTextInputPolicies(c, info, copy, false))
		assert.Equal(t, window == 256, info.ContextTruncation.Applied)
		assert.Len(t, original.Messages, 2)
		assert.Empty(t, info.CacheUsageSimulation.Reason)
		assert.False(t, info.CacheUsageSimulation.HasCache)
		info.ObserveCacheUsage(types.RelayFormatOpenAI, []byte(`{"usage":{"prompt_tokens":1000,"prompt_tokens_details":{"cached_tokens":400}}}`))
		assert.True(t, info.CacheUsageSimulation.HasCache)
	}
}

// TestInputPolicyCacheHistoryEligibility keeps normal text history eligible without hiding later media.
func TestInputPolicyCacheHistoryEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, body, reason string
		chat               bool
	}{
		{"encrypted reasoning and compaction", `{"model":"MODEL_X","max_output_tokens":10,"input":[{"type":"reasoning","encrypted_content":"opaque"},{"type":"compaction","encrypted_content":"opaque"},{"role":"user","content":"latest"}]}`, "", false},
		{"custom tool text", `{"model":"MODEL_X","max_output_tokens":10,"input":[{"type":"custom_tool_call","call_id":"a","input":"lookup"},{"type":"custom_tool_call_output","call_id":"a","output":"result"},{"role":"user","content":"latest"}]}`, "", false},
		{"legacy tool text", `{"model":"MODEL_X","max_tokens":10,"messages":[{"role":"assistant","function_call":{"name":"lookup","arguments":"{}"}},{"role":"function","name":"lookup","content":"result"},{"role":"user","content":"latest"}]}`, "", true},
		{"image after reasoning", `{"model":"MODEL_X","input":[{"type":"reasoning","encrypted_content":"opaque"},{"role":"user","content":[{"type":"input_image","image_url":"url"}]}]}`, "multimodal", false},
		{"custom tool image", `{"model":"MODEL_X","input":[{"type":"custom_tool_call_output","output":[{"type":"input_image","image_url":"url"}]}]}`, "multimodal", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			var request dto.Request = &dto.OpenAIResponsesRequest{}
			if tc.chat {
				request = &dto.GeneralOpenAIRequest{}
			}
			require.NoError(t, common.Unmarshal([]byte(tc.body), request))
			before, err := common.Marshal(request)
			require.NoError(t, err)
			info := convertedResponsesViaChatTestInfo("http://127.0.0.1", false)
			info.ChannelOtherSettings.ContextTruncation = &dto.ContextTruncationPolicy{Models: map[string]dto.ContextTruncationRule{"MODEL_X": {Mode: "off"}}}
			info.CacheUsageSimulation = &relaycommon.CacheUsageState{Presence: "unknown"}
			info.PriceData = types.PriceData{ModelRatio: 1, CompletionRatio: 2, CacheRatio: 0.1, CacheCreationRatio: 1.25, GroupRatioInfo: types.GroupRatioInfo{GroupRatio: 1}}
			reserve := &reserveCapture{}
			info.Billing = reserve
			info.SetEstimatePromptTokens(1000)
			require.Nil(t, prepareTextInputPolicies(c, info, request, false))
			assert.Equal(t, tc.reason, info.CacheUsageSimulation.Reason)
			if tc.reason == "" {
				assert.GreaterOrEqual(t, reserve.target, 1095, "reserve must cover simulated cache creation")
			}
			after, err := common.Marshal(request)
			require.NoError(t, err)
			assert.JSONEq(t, string(before), string(after), "cache eligibility must not rewrite request history")
		})
	}
}

// TestContextOutputLimitFinalGate verifies conditional overrides and rejects final growth before I/O.
func TestContextOutputLimitFinalGate(t *testing.T) {
	service.InitHttpClient()
	for _, tc := range []struct {
		name                 string
		initial, replacement uint
		reject               bool
	}{
		{"condition-miss", 16000, 65536, false},
		{"condition-hit", 100000, 65536, false},
		{"final-growth", 64, 215599, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Equal(t, uint64(min(tc.initial, tc.replacement)), gjson.GetBytes(body, "max_tokens").Uint())
				w.WriteHeader(http.StatusOK)
			}))
			defer upstream.Close()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			info := convertedResponsesViaChatTestInfo(upstream.URL, false)
			info.RelayFormat = types.RelayFormatOpenAI
			info.RequestConversionChain = []types.RelayFormat{types.RelayFormatOpenAI}
			info.ChannelRoutePlan = nil
			info.ChannelOtherSettings.ContextTruncation = &dto.ContextTruncationPolicy{Models: map[string]dto.ContextTruncationRule{
				"MODEL_X": {Mode: "custom", WindowTokens: 220000, OutputReserveTokens: common.GetPointer(32000)},
			}}
			op := map[string]interface{}{"mode": "set", "path": "max_tokens", "value": tc.replacement}
			if !tc.reject {
				op["conditions"] = []interface{}{map[string]interface{}{"path": "max_tokens", "mode": "gt", "value": 65536}}
			}
			info.ParamOverride = map[string]interface{}{"operations": []interface{}{op}}
			request := &dto.GeneralOpenAIRequest{Model: "MODEL_X", MaxTokens: &tc.initial, Messages: []dto.Message{{Role: "user", Content: "hello final budget"}}}
			require.Nil(t, prepareTextInputPolicies(c, info, request, false))
			body, err := common.Marshal(request)
			require.NoError(t, err)
			body, err = relaycommon.ApplyParamOverrideWithRelayInfo(body, info)
			require.NoError(t, err)
			adaptor := GetAdaptor(constant.APITypeOpenAI)
			adaptor.Init(info)
			result, err := adaptor.DoRequest(c, info, strings.NewReader(string(body)))
			if tc.reject {
				require.ErrorContains(t, err, "final_budget_exceeded")
				assert.Zero(t, calls)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)
				response, ok := result.(*http.Response)
				require.True(t, ok)
				require.NoError(t, response.Body.Close())
				assert.Equal(t, 1, calls)
			}
			assert.Equal(t, tc.initial, *request.MaxTokens)
		})
	}
}

func (r *rejectedPolicyReserve) ReserveBeforeSubmit(quota int) error { return r.Reserve(quota) }
