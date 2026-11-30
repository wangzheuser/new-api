package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	rootdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpstreamMessageChannelRule(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	db := modelManagementDB(t, "sqlite", "")
	require.NoError(t, db.AutoMigrate(&model.Log{}, &model.UserSubscription{}))
	require.NoError(t, db.Create(&model.User{Id: 1, Username: "fixture", Group: "default", Quota: 1000000, Status: common.UserStatusEnabled}).Error)
	oldRetry, oldMemory, oldRedis := common.RetryTimes, common.MemoryCacheEnabled, common.RedisEnabled
	oldRatio := ratio_setting.ModelRatio2JSONString()
	settings := operation_setting.GetGeneralSetting()
	oldOverride := settings.DefaultFinalErrorOverride
	common.RetryTimes, common.MemoryCacheEnabled, common.RedisEnabled = 0, false, false
	settings.DefaultFinalErrorOverride = finalErrorOverrideForTest("fallback unavailable", 503, "service_unavailable")
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"UPSTREAM_TEST":0}`))
	t.Cleanup(func() {
		common.RetryTimes, common.MemoryCacheEnabled, common.RedisEnabled = oldRetry, oldMemory, oldRedis
		settings.DefaultFinalErrorOverride = oldOverride
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(oldRatio))
	})
	service.InitHttpClient()
	const message = "This content was flagged for possible cybersecurity risk. Apply at https://example.com/access."
	rule := map[string]any{"operations": []any{map[string]any{
		"phase": "final_error", "mode": "return_error", "value": map[string]any{"message_from": "upstream_message", "status_code": 403, "code": "permission_error"},
		"conditions": []any{map[string]any{"source": "context", "path": "last_error.upstream_message", "mode": "contains", "value": "flagged for possible cybersecurity risk"}},
	}}}
	require.NoError(t, relaycommon.ValidateParamOverride(rule))
	ruleJSON, err := common.Marshal(rule)
	require.NoError(t, err)
	protocols := []struct {
		name              string
		format            types.RelayFormat
		endpoint          constant.EndpointType
		path, body, start string
	}{
		{"chat", types.RelayFormatOpenAI, constant.EndpointTypeOpenAI, "/v1/chat/completions", `{"model":"UPSTREAM_TEST","messages":[{"role":"user","content":"hello"}]}`, `{"id":"chat_fixture","choices":[{"index":0,"delta":{"role":"assistant"}}]}`},
		{"responses", types.RelayFormatOpenAIResponses, constant.EndpointTypeOpenAIResponse, "/v1/responses", `{"model":"UPSTREAM_TEST","input":"hello"}`, `{"type":"response.created","response":{"id":"resp_fixture","object":"response","status":"in_progress","output":[]}}`},
		{"claude", types.RelayFormatClaude, constant.EndpointTypeAnthropic, "/v1/messages", `{"model":"UPSTREAM_TEST","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`, `{"type":"message_start","message":{"id":"msg_fixture","type":"message","role":"assistant","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}`},
		{"gemini", types.RelayFormatGemini, constant.EndpointTypeGemini, "/v1beta/models/UPSTREAM_TEST:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`, `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"prefix"}]}}]}`},
	}
	for _, upstreamProtocol := range protocols {
		for _, client := range protocols {
			// The existing converter registry has no direct Claude/Gemini route.
			if (client.name == "claude" && upstreamProtocol.name == "gemini") || (client.name == "gemini" && upstreamProtocol.name == "claude") {
				continue
			}
			for _, mode := range []string{"http", "json", "sse_initial", "sse_started"} {
				for _, stream := range []bool{false, true} {
					if (strings.HasPrefix(mode, "sse") && !stream) || (mode == "json" && stream) {
						continue
					}
					t.Run(fmt.Sprintf("%s_to_%s/%s/stream=%t", client.name, upstreamProtocol.name, mode, stream), func(t *testing.T) {
						upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							errorBody := fmt.Sprintf(`{"error":{"message":%q,"type":"permission_error","code":403,"status":"PERMISSION_DENIED"}}`, message)
							if strings.HasPrefix(mode, "sse") {
								w.Header().Set("Content-Type", "text/event-stream")
								if mode == "sse_started" {
									fmt.Fprintf(w, "data: %s\n\n", upstreamProtocol.start)
								}
								if upstreamProtocol.name == "responses" {
									errorBody = fmt.Sprintf(`{"type":"response.failed","response":{"id":"resp_fixture","status":"failed","error":{"message":%q,"code":"permission_error"}}}`, message)
								}
								fmt.Fprintf(w, "data: %s\n\n", errorBody)
								return
							}
							w.Header().Set("Content-Type", "application/json")
							if mode == "http" {
								w.WriteHeader(403)
							}
							fmt.Fprint(w, errorBody)
						}))
						defer upstream.Close()
						channel := &model.Channel{Name: "upstream-rule", Type: constant.ChannelTypeOpenAI, Key: "fixture", Status: common.ChannelStatusEnabled, Group: "default", Models: "UPSTREAM_TEST", BaseURL: &upstream.URL, ParamOverride: common.GetPointer(string(ruleJSON))}
						channel.SetSetting(rootdto.ChannelSettings{ProtocolPolicy: &rootdto.ChannelProtocolPolicy{Native: map[constant.EndpointType]rootdto.ProtocolCapability{upstreamProtocol.endpoint: {NonStream: true, Stream: true}}, AutoConvert: true}})
						require.NoError(t, db.Create(channel).Error)
						require.NoError(t, channel.AddAbilities(db))
						router := gin.New()
						router.POST("/*path", func(c *gin.Context) {
							c.Set("id", 1)
							c.Set("user_id", 1)
							for _, key := range []string{"group", "token_group", "user_group"} {
								c.Set(key, "default")
							}
							c.Set(common.RequestIdKey, "upstream-rule-test")
							require.Nil(t, middleware.SetupContextForSelectedChannel(c, channel, "UPSTREAM_TEST"))
							Relay(c, client.format)
						})
						var body map[string]any
						require.NoError(t, common.UnmarshalJsonStr(client.body, &body))
						if client.name != "gemini" {
							body["stream"] = stream
						}
						requestBody, err := common.Marshal(body)
						require.NoError(t, err)
						path := client.path
						if client.name == "gemini" && stream {
							path = strings.Replace(path, ":generateContent", ":streamGenerateContent?alt=sse", 1)
						}
						response := httptest.NewRecorder()
						request := httptest.NewRequest("POST", path, strings.NewReader(string(requestBody)))
						request.Header.Set("Content-Type", "application/json")
						router.ServeHTTP(response, request)
						assert.Contains(t, []int{200, 403}, response.Code, response.Body.String())
						assert.Equal(t, 1, strings.Count(response.Body.String(), types.WithOpenAIError(types.OpenAIError{Message: message}, 403).MaskSensitiveError()), response.Body.String())
						assert.NotContains(t, response.Body.String(), "upstream protocol error:")
						assert.NotContains(t, response.Body.String(), "request id:")
						assert.NotContains(t, response.Body.String(), "fallback unavailable")
						if client.name == "gemini" {
							assert.Contains(t, response.Body.String(), `"status":"PERMISSION_DENIED"`)
						}
					})
				}
			}
		}
	}
}

func TestUpstreamMessageRuleValidationAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name, phase string
		value       map[string]any
		valid       bool
	}{
		{"valid", "final_error", map[string]any{"message_from": "upstream_message"}, true},
		{"unknown source", "final_error", map[string]any{"message_from": "last_error"}, false},
		{"both sources", "final_error", map[string]any{"message_from": "upstream_message", "message": "fixed"}, false},
		{"request phase", "request", map[string]any{"message_from": "upstream_message"}, false},
		{"response phase", "response", map[string]any{"message_from": "upstream_message"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := relaycommon.ValidateParamOverride(map[string]any{"operations": []any{map[string]any{"phase": tc.phase, "mode": "return_error", "value": tc.value}}})
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
	override := map[string]any{"operations": []any{
		map[string]any{"phase": "final_error", "mode": "return_error", "value": map[string]any{"message_from": "upstream_message"}, "conditions": []any{map[string]any{"path": "last_error.code", "mode": "full", "value": "provider_error"}}},
		map[string]any{"phase": "final_error", "mode": "return_error", "value": "fallback"},
	}}
	info := &relaycommon.RelayInfo{LastError: types.NewOpenAIError(fmt.Errorf("internal body"), "provider_error", 502)}
	mapped, matched, err := relaycommon.ApplyFinalErrorOverride(override, info)
	require.NoError(t, err)
	require.True(t, matched)
	assert.Equal(t, "fallback", mapped.Error())
	info.LastError.UpstreamMessage = "  exact provider message  "
	mapped, matched, err = relaycommon.ApplyFinalErrorOverride(override, info)
	require.NoError(t, err)
	require.True(t, matched)
	assert.Equal(t, info.LastError.UpstreamMessage, mapped.Error())
	assert.True(t, mapped.PreserveMessage)
}
