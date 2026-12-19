package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	rootdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestHTTPRelayAttemptLogs(t *testing.T) {
	for _, tc := range []struct {
		name     string
		retries  int
		recover  bool
		attempts int
	}{
		{"retry succeeds", 1, true, 2},
		{"five failures", 4, false, 5},
		{"no retry", 0, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialect := os.Getenv("ATTEMPT_LOG_DB")
			if dialect == "" {
				dialect = "sqlite"
			}
			db := modelManagementDB(t, dialect, os.Getenv("TEST_"+strings.ToUpper(dialect)+"_DSN"))
			require.NoError(t, db.AutoMigrate(&model.Log{}))
			require.NoError(t, db.Create(&model.User{Id: 1, Username: "fixture", Group: "default", Quota: 1000000, Status: common.UserStatusEnabled}).Error)
			oldRetry, oldMemory, oldRedis := common.RetryTimes, common.MemoryCacheEnabled, common.RedisEnabled
			oldAuto, oldErrorLog := common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled
			oldRatio := ratio_setting.ModelRatio2JSONString()
			settings := operation_setting.GetGeneralSetting()
			oldOverride := settings.DefaultFinalErrorOverride
			common.RetryTimes, common.MemoryCacheEnabled, common.RedisEnabled = tc.retries, false, false
			common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = false, true
			settings.DefaultFinalErrorOverride = finalErrorOverrideForTest("mapped final error", 503, "model_unavailable")
			require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"ATTEMPT_TEST":0}`))
			t.Cleanup(func() {
				common.RetryTimes, common.MemoryCacheEnabled, common.RedisEnabled = oldRetry, oldMemory, oldRedis
				common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = oldAuto, oldErrorLog
				settings.DefaultFinalErrorOverride = oldOverride
				require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(oldRatio))
			})
			service.InitHttpClient()
			attempts := 0
			const requestID = "attempt-log-regression"
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts++
				if attempts > 1 {
					_, total, err := model.GetAllLogs(model.LogTypeUnknown, 0, 0, "", "", "", 0, 20, 0, "", requestID, "", true)
					assert.NoError(t, err)
					assert.Zero(t, total, "a failed attempt is not a final request result")
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.recover && attempts == tc.attempts {
					_, _ = fmt.Fprint(w, `{"id":"test","object":"chat.completion","model":"ATTEMPT_TEST","choices":[{"index":0,"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
					return
				}
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = fmt.Fprintf(w, `{"error":{"message":"raw attempt %d","type":"rate_limit_error","code":"rate_limit"}}`, attempts)
			}))
			defer upstream.Close()
			var first *model.Channel
			for i := range tc.attempts {
				channel := &model.Channel{Name: fmt.Sprintf("attempt-%d", i+1), Type: constant.ChannelTypeOpenAI, Key: "fixture", Status: common.ChannelStatusEnabled, Group: "default", Models: "ATTEMPT_TEST", BaseURL: &upstream.URL, Priority: common.GetPointer(int64(100 - i))}
				require.NoError(t, db.Create(channel).Error)
				require.NoError(t, channel.AddAbilities(db))
				if first == nil {
					first = channel
				}
			}
			router := gin.New()
			router.POST("/v1/chat/completions", func(c *gin.Context) {
				c.Set("id", 1)
				c.Set("user_id", 1)
				c.Set("group", "default")
				c.Set("token_group", "default")
				c.Set("user_group", "default")
				c.Set(common.RequestIdKey, requestID)
				require.Nil(t, middleware.SetupContextForSelectedChannel(c, first, "ATTEMPT_TEST"))
				Relay(c, types.RelayFormatOpenAI)
			})
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"ATTEMPT_TEST","messages":[{"role":"user","content":"hello"}],"max_tokens":16}`))
			request.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(response, request)
			require.Equal(t, tc.attempts, attempts, response.Body.String())
			failures := tc.attempts
			if tc.recover {
				failures--
				assert.Contains(t, response.Body.String(), "recovered")
			} else {
				assert.Equal(t, 503, response.Code)
				assert.Contains(t, response.Body.String(), "mapped final error")
			}
			var rows []model.Log
			require.NoError(t, db.Where("request_id = ?", requestID).Order("id").Find(&rows).Error)
			require.Len(t, rows, failures+1)
			for i, row := range rows[:failures] {
				assert.True(t, row.IsIntermediate)
				assert.Contains(t, row.Content, fmt.Sprintf("raw attempt %d", i+1))
			}
			final := rows[len(rows)-1]
			assert.False(t, final.IsIntermediate)
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(final.Other, &other))
			admin := other["admin_info"].(map[string]any)
			events, ok := admin["request_policy"].([]any)
			require.True(t, ok, "final logs preserve request policy decisions")
			failureEvents := 0
			for _, item := range events {
				event := item.(map[string]any)
				if event["decision"].(map[string]any)["action"] == "failure" {
					failureEvents++
				}
			}
			assert.Equal(t, failures, failureEvents)
			assert.Len(t, admin["use_channel"], tc.attempts)
			lastDecision := events[len(events)-1].(map[string]any)["decision"].(map[string]any)
			if tc.recover {
				assert.Equal(t, "request_completed", lastDecision["reason"])
			} else {
				assert.Equal(t, float64(tc.retries+1), admin["attempt_limit"])
				assert.Contains(t, final.Content, "mapped final error")
				assert.Equal(t, "attempt_budget_exhausted", lastDecision["reason"])
			}
		})
	}
}

// TestRelayClientErrorLogContent verifies that final logs use the structured client-facing error.
func TestRelayClientErrorLogContent(t *testing.T) {
	t.Run("OpenAI structured error", func(t *testing.T) {
		err := types.WithOpenAIError(types.OpenAIError{
			Message: "最终响应",
			Type:    "upstream_error",
			Code:    "upstream_error",
		}, http.StatusServiceUnavailable)
		err.SetMessage("internal wrapper (request id: req-test)")

		require.Equal(t, "status_code=503, 最终响应", relayClientErrorLogContent(err, types.RelayFormatOpenAI))
	})

	t.Run("Claude structured error", func(t *testing.T) {
		err := types.WithClaudeError(types.ClaudeError{
			Message: "最终响应",
			Type:    "upstream_error",
		}, http.StatusServiceUnavailable)
		err.SetMessage("internal wrapper (request id: req-test)")

		require.Equal(t, "status_code=503, 最终响应", relayClientErrorLogContent(err, types.RelayFormatClaude))
	})

	t.Run("local error includes request id", func(t *testing.T) {
		err := types.NewErrorWithStatusCode(errors.New("最终响应"), types.ErrorCodeBadResponseStatusCode, http.StatusServiceUnavailable)
		err.SetMessage("最终响应 (request id: req-test)")

		require.Equal(
			t,
			"status_code=503, 最终响应 (request id: req-test)",
			relayClientErrorLogContent(err, types.RelayFormatOpenAI),
		)
	})
}

// TestRecordRelayErrorLogPersistsIntermediateState protects final-only queries from in-flight retries.
func TestRecordRelayErrorLogPersistsIntermediateState(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))

	previousErrorLogEnabled := constant.ErrorLogEnabled
	constant.ErrorLogEnabled = true
	t.Cleanup(func() {
		constant.ErrorLogEnabled = previousErrorLogEnabled
	})

	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Set("id", 1)
	ctx.Set("username", "test-user")
	ctx.Set("original_model", "test-model")
	ctx.Set(common.RequestIdKey, "req-intermediate")

	relayError := types.NewOpenAIError(
		errors.New("upstream unavailable"),
		types.ErrorCodeBadResponseStatusCode,
		http.StatusServiceUnavailable,
	)
	recordRelayErrorLog(ctx, nil, relayError, "", nil, true)

	ctx.Set(common.RequestIdKey, "req-terminal")
	recordRelayErrorLog(ctx, nil, relayError, "", nil, false)

	var logs []model.Log
	require.NoError(t, db.Order("id").Find(&logs).Error)
	require.Len(t, logs, 2)
	require.True(t, logs[0].IsIntermediate)
	require.False(t, logs[1].IsIntermediate)
}

// TestRecordRelayErrorLogKeepsAttemptIdentity preserves transport evidence across public mapping.
func TestRecordRelayErrorLogKeepsAttemptIdentity(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))
	previous := constant.ErrorLogEnabled
	constant.ErrorLogEnabled = true
	t.Cleanup(func() { constant.ErrorLogEnabled = previous })
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	ctx.Set("id", 1)
	ctx.Set("original_model", "client-alias")
	ctx.Set(common.RequestIdKey, "transport-evidence")
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "actual-model"}}
	raw := types.NewErrorWithStatusCode(errors.New("upstream unavailable"), types.ErrorCodeBadResponseStatusCode, 503, types.ErrOptionWithUpstreamStatusCode(503))
	public := types.NewErrorWithStatusCode(errors.New("mapped error"), "public_error", 502)
	recordRelayErrorLog(ctx, info, public, "", raw, false)
	var entry model.Log
	require.NoError(t, db.First(&entry).Error)
	var other map[string]interface{}
	require.NoError(t, common.UnmarshalJsonStr(entry.Other, &other))
	assert.Equal(t, "actual-model", other["upstream_model_name"])
	admin := other["admin_info"].(map[string]interface{})
	assert.Equal(t, float64(503), admin["upstream_status_code"])
	assert.Equal(t, float64(502), other["status_code"])
	ctx.Set(common.RequestIdKey, "local-public-503")
	recordRelayErrorLog(ctx, nil, types.NewErrorWithStatusCode(errors.New("local failure"), types.ErrorCodeDoRequestFailed, 503), "", nil, false)
	var local model.Log
	require.NoError(t, db.Where("request_id = ?", "local-public-503").First(&local).Error)
	var localOther map[string]interface{}
	require.NoError(t, common.UnmarshalJsonStr(local.Other, &localOther))
	assert.NotContains(t, localOther["admin_info"], "upstream_status_code")
}

// TestRecordRelayErrorLogPreservesDiscardedResponseOverrideAttempt verifies a
// failed attempt keeps its response-stage skip reason before retry state resets.
func TestRecordRelayErrorLogPreservesDiscardedResponseOverrideAttempt(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))

	previousErrorLogEnabled := constant.ErrorLogEnabled
	constant.ErrorLogEnabled = true
	t.Cleanup(func() {
		constant.ErrorLogEnabled = previousErrorLogEnabled
	})

	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Set("id", 1)
	ctx.Set("username", "test-user")
	ctx.Set("original_model", "test-model")
	ctx.Set(common.RequestIdKey, "req-response-override-attempt")
	decision := &relaycommon.ResponseOverrideDecision{
		Configured:       true,
		NotAppliedReason: relaycommon.ResponseOverrideNotAppliedRelayError,
		Billable:         true,
	}
	info := &relaycommon.RelayInfo{ResponseOverride: decision}
	relayError := types.NewOpenAIError(
		errors.New("upstream unavailable"),
		types.ErrorCodeBadResponseStatusCode,
		http.StatusServiceUnavailable,
	)

	recordRelayErrorLog(ctx, info, relayError, "", nil, true)

	var log model.Log
	require.NoError(t, db.First(&log).Error)
	var other map[string]interface{}
	require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
	adminInfo, ok := other["admin_info"].(map[string]interface{})
	require.True(t, ok)
	responseOverride, ok := adminInfo["response_override"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, true, responseOverride["configured"])
	assert.Equal(t, relaycommon.ResponseOverrideNotAppliedRelayError, responseOverride["not_applied_reason"])
}

func TestRecordRelayErrorLogPersistsProtocolRouteAndNormalizationAudit(t *testing.T) {
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Log{}))

	previousErrorLogEnabled := constant.ErrorLogEnabled
	constant.ErrorLogEnabled = true
	t.Cleanup(func() {
		constant.ErrorLogEnabled = previousErrorLogEnabled
	})

	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	ctx.Set("id", 1)
	ctx.Set("username", "test-user")
	ctx.Set("original_model", "MODEL_X")
	ctx.Set("channel_id", 54)
	ctx.Set(common.RequestIdKey, "req-protocol-audit")
	info := &relaycommon.RelayInfo{
		RelayFormat:             types.RelayFormatClaude,
		RequestConversionChain:  []types.RelayFormat{types.RelayFormatClaude},
		FinalRequestRelayFormat: types.RelayFormatClaude,
		ChannelRoutePlan: &types.ChannelRoutePlan{
			RouteMode:           types.ChannelRouteModeNormalized,
			ClientRelayFormat:   types.RelayFormatClaude,
			UpstreamRelayFormat: types.RelayFormatClaude,
			UpstreamPath:        "/v1/messages",
			RequestNormalizer:   "anthropic_messages_compatible",
			CapabilitySource:    "model_override",
		},
		ProtocolNormalization: &types.ProtocolNormalizationAudit{
			Normalizer:                    "anthropic_messages_compatible",
			ReasoningOnlyAssistantDropped: 1,
			EmptyAssistantMessagesDropped: 1,
			ToolIDsNormalized:             2,
		},
	}
	relayError := types.NewOpenAIError(
		errors.New("upstream rejected request"),
		types.ErrorCodeBadResponseStatusCode,
		http.StatusBadRequest,
	)

	recordRelayErrorLog(ctx, info, relayError, "", nil, false)

	var log model.Log
	require.NoError(t, db.First(&log).Error)
	var other map[string]interface{}
	require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
	adminInfo, ok := other["admin_info"].(map[string]interface{})
	require.True(t, ok)
	protocolRoute, ok := adminInfo["protocol_route"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, string(types.ChannelRouteModeNormalized), protocolRoute["mode"])
	assert.Equal(t, "anthropic_messages_compatible", protocolRoute["request_normalizer"])
	protocolNormalization, ok := adminInfo["protocol_normalization"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, float64(1), protocolNormalization["reasoning_only_assistant_dropped"])
	assert.Equal(t, float64(1), protocolNormalization["empty_assistant_messages_dropped"])
	assert.Equal(t, float64(2), protocolNormalization["tool_ids_normalized"])
	assert.Equal(t, []interface{}{"Claude Messages"}, other["request_conversion"])
	assert.Equal(t, string(types.RelayFormatClaude), other["final_request_relay_format"])
}

// TestResolveConfiguredFinalRelayError verifies channel precedence, system fallback, and leak-safe fallback.
func TestResolveConfiguredFinalRelayError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	settings := operation_setting.GetGeneralSetting()
	previous := settings.DefaultFinalErrorOverride
	t.Cleanup(func() {
		settings.DefaultFinalErrorOverride = previous
	})
	settings.DefaultFinalErrorOverride = finalErrorOverrideForTest("系统错误", 503, "default_error")

	relayInfo := &relaycommon.RelayInfo{
		LastError: types.WithOpenAIError(types.OpenAIError{
			Message: "raw upstream error",
			Code:    "upstream_error",
		}, http.StatusServiceUnavailable),
		ChannelMeta: &relaycommon.ChannelMeta{
			ParamOverride: finalErrorOverrideForTest("渠道错误", 502, "channel_error"),
		},
	}

	mapped := resolveConfiguredFinalRelayError(ctx, relayInfo)
	require.Equal(t, http.StatusBadGateway, mapped.StatusCode)
	require.Equal(t, types.ErrorCode("channel_error"), mapped.GetErrorCode())
	require.Equal(t, "渠道错误", mapped.ToOpenAIError().Message)

	relayInfo.ChannelMeta.ParamOverride = nil
	mapped = resolveConfiguredFinalRelayError(ctx, relayInfo)
	require.Equal(t, http.StatusServiceUnavailable, mapped.StatusCode)
	require.Equal(t, types.ErrorCode("default_error"), mapped.GetErrorCode())
	require.Equal(t, "系统错误", mapped.ToOpenAIError().Message)

	settings.DefaultFinalErrorOverride = nil
	mapped = resolveConfiguredFinalRelayError(ctx, relayInfo)
	require.Equal(t, http.StatusBadGateway, mapped.StatusCode)
	require.Equal(t, types.ErrorCodeBadResponse, mapped.GetErrorCode())
	require.Equal(t, http.StatusText(http.StatusBadGateway), mapped.ToOpenAIError().Message)
}

func finalErrorOverrideForTest(message string, statusCode int, code string) map[string]interface{} {
	return map[string]interface{}{
		"operations": []interface{}{
			map[string]interface{}{
				"phase": "final_error",
				"mode":  "return_error",
				"value": map[string]interface{}{
					"message":     message,
					"status_code": statusCode,
					"code":        code,
					"type":        "new_api_error",
				},
			},
		},
	}
}

func TestHTTPRelayProtocolFallbackLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name             string
		status           int
		message          string
		enabled, allFail bool
		retries, want    int
		multiKey         bool
	}{
		{"explicit refusal", 400, "This model is only supported on /v1/responses", true, false, 2, 2, false},
		{"multi-key fallback", 400, "This model is only supported on /v1/responses", true, false, 2, 2, true},
		{"explicit endpoint", 404, "Model not supported on this endpoint", true, false, 2, 2, false},
		{"disabled", 400, "This model is only supported on /v1/responses", false, false, 2, 1, false},
		{"ambiguous not found", 404, "model does not exist", true, false, 0, 1, false},
		{"authentication", 401, "invalid credentials", true, false, 0, 1, false},
		{"rate limit", 429, "rate limit exceeded", true, false, 0, 1, false},
		{"budget exhausted", 400, "This model is only supported on /v1/responses", true, false, 0, 1, false},
		{"all protocols refused", 400, "Model not supported on this endpoint", true, true, 4, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialect := os.Getenv("ATTEMPT_LOG_DB")
			if dialect == "" {
				dialect = "sqlite"
			}
			db := modelManagementDB(t, dialect, os.Getenv("TEST_"+strings.ToUpper(dialect)+"_DSN"))
			require.NoError(t, db.AutoMigrate(&model.Log{}, &model.UserSubscription{}))
			require.NoError(t, db.Create(&model.User{Id: 1, Username: "fixture", Group: "default", Quota: 1000000, Status: common.UserStatusEnabled}).Error)
			oldRetry, oldMemory, oldRedis := common.RetryTimes, common.MemoryCacheEnabled, common.RedisEnabled
			oldRatio := ratio_setting.ModelRatio2JSONString()
			common.RetryTimes, common.MemoryCacheEnabled, common.RedisEnabled = tc.retries, false, false
			require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"PROTOCOL_TEST":0}`))
			t.Cleanup(func() {
				common.RetryTimes, common.MemoryCacheEnabled, common.RedisEnabled = oldRetry, oldMemory, oldRedis
				require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(oldRatio))
			})
			service.InitHttpClient()
			paths := []string{}
			keys := []string{}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				keys = append(keys, r.Header.Get("Authorization"))
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/v1/chat/completions" || tc.allFail {
					w.WriteHeader(tc.status)
					fmt.Fprintf(w, `{"error":{"message":%q,"type":"invalid_request_error"}}`, tc.message)
					return
				}
				fmt.Fprint(w, `{"id":"resp_fixture","object":"response","model":"PROTOCOL_TEST","status":"completed","output":[{"id":"msg_fixture","type":"message","role":"assistant","content":[{"type":"output_text","text":"recovered","annotations":[]}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
			}))
			defer upstream.Close()
			channel := &model.Channel{Name: "protocol-fixture", Type: 1, Key: "fixture", Status: common.ChannelStatusEnabled, Group: "default", Models: "PROTOCOL_TEST", BaseURL: &upstream.URL}
			if tc.multiKey {
				channel.Key = "fixture-a\nfixture-b"
				channel.ChannelInfo = model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}
			}
			channel.SetSetting(rootdto.ChannelSettings{ProtocolPolicy: &rootdto.ChannelProtocolPolicy{Native: map[constant.EndpointType]rootdto.ProtocolCapability{constant.EndpointTypeOpenAI: {NonStream: true}, constant.EndpointTypeOpenAIResponse: {NonStream: true}}, AutoConvert: true, RuntimeFallback: tc.enabled}})
			require.NoError(t, db.Create(channel).Error)
			require.NoError(t, channel.AddAbilities(db))
			require.NoError(t, service.ClearProtocolObservations(context.Background(), channel.Id))
			router := gin.New()
			router.POST("/v1/chat/completions", func(c *gin.Context) {
				for _, key := range []string{"id", "user_id"} {
					c.Set(key, 1)
				}
				for _, key := range []string{"group", "token_group", "user_group"} {
					c.Set(key, "default")
				}
				require.Nil(t, middleware.SetupContextForSelectedChannel(c, channel, "PROTOCOL_TEST"))
				Relay(c, types.RelayFormatOpenAI)
			})
			send := func() *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"PROTOCOL_TEST","messages":[{"role":"user","content":"hello"}]}`))
				r.Header.Set("Content-Type", "application/json")
				router.ServeHTTP(w, r)
				return w
			}
			response := send()
			assert.Len(t, paths, tc.want, response.Body.String())
			if tc.enabled && !tc.allFail && tc.want == 2 {
				require.Equal(t, 200, response.Code, response.Body.String())
				assert.Contains(t, response.Body.String(), "recovered")
				if tc.multiKey {
					require.Len(t, keys, 2)
					assert.Equal(t, keys[0], keys[1], "protocol fallback must retain the current credential")
					return
				}
				paths = nil
				second := send()
				require.Equal(t, 200, second.Code, second.Body.String())
				assert.Equal(t, []string{"/v1/responses"}, paths)
			}
		})
	}
}

func TestModelProtocolExceptionRoundTrip(t *testing.T) {
	kind := os.Getenv("ATTEMPT_LOG_DB")
	if kind == "" {
		kind = "sqlite"
	}
	db, _ := newAuditTestDatabase(t, kind, os.Getenv("TEST_"+strings.ToUpper(kind)+"_DSN"))
	require.NoError(t, db.AutoMigrate(&model.Channel{}))
	endpoint := constant.EndpointTypeOpenAI
	channel := model.Channel{Type: constant.ChannelTypeOpenAI, Name: "protocol-exception", Key: "fixture"}
	channel.SetSetting(rootdto.ChannelSettings{ProtocolPolicy: &rootdto.ChannelProtocolPolicy{
		Native:         map[constant.EndpointType]rootdto.ProtocolCapability{endpoint: {NonStream: true, Stream: true}},
		ModelOverrides: map[string]rootdto.ModelProtocolProfile{"sample": {Overrides: map[constant.EndpointType]rootdto.ProtocolCapabilityPatch{endpoint: {Stream: common.GetPointer(false)}}}},
	}})
	require.NoError(t, db.Create(&channel).Error)
	var read model.Channel
	require.NoError(t, db.First(&read, channel.Id).Error)
	settings, err := read.ReadSetting()
	require.NoError(t, err)
	require.NotNil(t, settings.ProtocolPolicy)
	require.NoError(t, settings.ProtocolPolicy.Validate())
	for _, tc := range []struct {
		model     string
		stream    bool
		available bool
	}{{"sample", true, false}, {"sample", false, true}, {"other", true, true}} {
		plan, err := service.PlanChannelProtocolRoute(&read, tc.model, "/v1/chat/completions", tc.stream)
		require.NoError(t, err)
		assert.Equal(t, tc.available, plan != nil)
	}
}

// TestHTTPRelayBufferedAttempts keeps failed candidates off the client wire and
// settles only the one successfully delivered attempt, across text protocols.
func TestHTTPRelayBufferedAttempts(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, fault string
		attempts              int
		success, nonstream    bool
	}{
		{"Responses normalized partial failure recovers", "responses", "failed", 2, true, false},
		{"Responses five failures refund once", "responses", "failed", 5, false, false},
		{"Responses status configuration excludes failure", "responses", "excluded", 1, false, false},
		{"Responses explicitSkipRetry stops before upstream", "responses", "skip", 0, false, false},
		{"Responses client cancel stops retry", "responses", "cancel", 1, false, false},
		{"Responses nonstream error does not leak", "responses", "http", 2, true, true},
		{"Responses heartbeat survives HTTP error retry", "responses", "http-ping", 2, true, false},
		{"Responses real commit writer failure", "responses", "commit", 1, false, false},
		{"Responses short commit writer failure", "responses", "short-commit", 1, false, false},
		{"Responses metadata-only EOF recovers", "responses", "metadata", 2, true, false},
		{"Responses first-payload timeout recovers", "responses", "timeout", 2, true, false},
		{"Responses metadata first-payload timeout recovers", "responses", "metadata-timeout", 2, true, false},
		{"Responses success waits for complete candidate", "responses", "gated", 1, true, false},
		{"Responses max_output_tokens incomplete succeeds", "responses", "incomplete", 1, true, false},
		{"Responses failed usage cannot pollute retry", "responses", "usage", 2, true, false},
		{"Chat partial failure recovers", "chat", "partial", 2, true, false},
		{"Responses via Chat converter partial failure recovers", "responses-via-chat", "failed", 2, true, false},
		{"Claude partial failure recovers", "claude", "failed", 2, true, false},
		{"Gemini error frame recovers", "gemini", "failed", 2, true, false},
		{"Gemini missing terminal retries", "gemini", "missing-terminal", 2, true, false},
		{"Chat nonstream error does not leak", "chat", "http", 2, true, true},
		{"Claude nonstream error does not leak", "claude", "http", 2, true, true},
		{"Gemini nonstream error does not leak", "gemini", "http", 2, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialect := os.Getenv("ATTEMPT_LOG_DB")
			if dialect == "" {
				dialect = "sqlite"
			}
			db := modelManagementDB(t, dialect, os.Getenv("TEST_"+strings.ToUpper(dialect)+"_DSN"))
			connection, err := db.DB()
			require.NoError(t, err)
			// A notification can precede an outer transaction commit. One database
			// connection makes the following balance read wait for that commit.
			connection.SetMaxOpenConns(1)
			connection.SetMaxIdleConns(1)
			// Reuse the existing relay SQLite fixture and existing model schema.
			require.NoError(t, db.AutoMigrate(&model.Log{}, &model.Token{}, &model.UserSubscription{}, &model.UserGroupGrant{}))
			const initialQuota = 100000
			const requestID = "buffered-attempt-regression"
			require.NoError(t, db.Create(&model.User{Id: 1, Username: "fixture", Group: "default", Quota: initialQuota, Status: common.UserStatusEnabled}).Error)
			require.NoError(t, db.Create(&model.Token{Id: 1, UserId: 1, Key: "fixture-token", RemainQuota: initialQuota}).Error)
			oldRetry, oldAuto := common.RetryTimes, common.AutomaticDisableChannelEnabled
			oldBatch := common.BatchUpdateEnabled
			common.BatchUpdateEnabled = false
			oldCount, oldErrorLog, oldConsumeLog := constant.CountToken, constant.ErrorLogEnabled, common.LogConsumeEnabled
			oldRanges := operation_setting.AutomaticRetryStatusCodeRanges
			oldTimeout := common.GetRelayFirstPayloadTimeout()
			oldStreamingTimeout := constant.StreamingTimeout
			constant.StreamingTimeout = 30
			settings := operation_setting.GetGeneralSetting()
			oldOverride := settings.DefaultFinalErrorOverride
			oldPing, oldPingSeconds := settings.PingIntervalEnabled, settings.PingIntervalSeconds
			settings.PingIntervalEnabled, settings.PingIntervalSeconds = tc.fault == "http-ping", 1
			common.RetryTimes, common.AutomaticDisableChannelEnabled = 4, false
			constant.CountToken, constant.ErrorLogEnabled, common.LogConsumeEnabled = true, true, true
			operation_setting.AutomaticRetryStatusCodeRanges = []operation_setting.StatusCodeRange{{Start: 500, End: 599}}
			if tc.fault == "excluded" {
				operation_setting.AutomaticRetryStatusCodeRanges = []operation_setting.StatusCodeRange{{Start: 503, End: 503}}
			}
			common.SetRelayFirstPayloadTimeout(time.Minute)
			settings.DefaultFinalErrorOverride = finalErrorOverrideForTest("mapped final error", 503, "model_unavailable")
			require.NoError(t, ratio_setting.UpdateModelRatioByJSONString("{\"BUFFER_TEST\":1}"))
			t.Cleanup(func() {
				common.RetryTimes, common.AutomaticDisableChannelEnabled = oldRetry, oldAuto
				common.BatchUpdateEnabled = oldBatch
				constant.CountToken, constant.ErrorLogEnabled, common.LogConsumeEnabled = oldCount, oldErrorLog, oldConsumeLog
				operation_setting.AutomaticRetryStatusCodeRanges = oldRanges
				common.SetRelayFirstPayloadTimeout(oldTimeout)
				constant.StreamingTimeout = oldStreamingTimeout
				settings.DefaultFinalErrorOverride = oldOverride
				settings.PingIntervalEnabled, settings.PingIntervalSeconds = oldPing, oldPingSeconds
			})
			var refundWrites, reservedAmount atomic.Int32
			updates := make(chan struct{}, 16)
			require.NoError(t, db.Callback().Update().After("gorm:commit_or_rollback_transaction").Register("buffered-attempt-accounting", func(tx *gorm.DB) {
				if tx.Error != nil || tx.Statement.Table != "tokens" {
					return
				}
				if changes, ok := tx.Statement.Dest.(map[string]any); ok {
					if expression, ok := changes["remain_quota"].(clause.Expr); ok && len(expression.Vars) == 1 {
						if delta, ok := expression.Vars[0].(int); ok {
							if delta > 0 {
								reservedAmount.CompareAndSwap(0, int32(delta))
							} else if delta < 0 && int32(-delta) == reservedAmount.Load() {
								// A success may refund a difference; only restoring the
								// entire reservation is the request failure refund.
								refundWrites.Add(1)
							}
						}
					}
				}
				select {
				case updates <- struct{}{}:
				default:
				}
			}))
			service.InitHttpClient()
			response := &bufferedAttemptResponseWriter{ResponseRecorder: httptest.NewRecorder(), fail: tc.fault == "commit", short: tc.fault == "short-commit", heartbeat: make(chan struct{}, 1)}
			var attempts atomic.Int32
			var keysMu sync.Mutex
			var keys []string
			var reservedQuota int
			requestCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			prefix, terminal, successJSON := "", "", ""
			path, channelType := "/v1/responses", constant.ChannelTypeOpenAI
			var format types.RelayFormat = types.RelayFormatOpenAIResponses
			switch tc.protocol {
			case "responses":
				prefix = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_success\",\"status\":\"in_progress\"}}\n\ndata: {\"type\":\"response.in_progress\",\"response\":{\"id\":\"resp_success\",\"status\":\"in_progress\"}}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"recovered-content\"}\n\n"
				terminal = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_success\",\"status\":\"completed\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}}\n\n"
				successJSON = "{\"id\":\"resp_success\",\"object\":\"response\",\"model\":\"BUFFER_TEST\",\"status\":\"completed\",\"output\":[{\"id\":\"msg_success\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"recovered-content\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}"
			case "chat", "responses-via-chat":
				if tc.protocol == "chat" {
					path, format = "/v1/chat/completions", types.RelayFormatOpenAI
				} else {
					channelType = constant.ChannelTypeAdvancedCustom
				}
				prefix = "data: {\"id\":\"resp_success\",\"object\":\"chat.completion.chunk\",\"model\":\"BUFFER_TEST\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"recovered-content\"},\"finish_reason\":null}]}\n\n"
				terminal = "data: {\"id\":\"resp_success\",\"object\":\"chat.completion.chunk\",\"model\":\"BUFFER_TEST\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1,\"total_tokens\":3}}\n\ndata: [DONE]\n\n"
				successJSON = "{\"id\":\"resp_success\",\"object\":\"chat.completion\",\"model\":\"BUFFER_TEST\",\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\"recovered-content\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1,\"total_tokens\":3}}"
			case "claude":
				path, format, channelType = "/v1/messages", types.RelayFormatClaude, constant.ChannelTypeAnthropic
				prefix = "data: {\"type\":\"message_start\",\"message\":{\"id\":\"resp_success\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"BUFFER_TEST\",\"content\":[],\"usage\":{\"input_tokens\":2,\"output_tokens\":0}}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"recovered-content\"}}\n\n"
				terminal = "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\ndata: {\"type\":\"message_stop\"}\n\n"
				successJSON = "{\"id\":\"resp_success\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"BUFFER_TEST\",\"content\":[{\"type\":\"text\",\"text\":\"recovered-content\"}],\"stop_reason\":\"end_turn\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}"
			case "gemini":
				path, format, channelType = "/v1beta/models/BUFFER_TEST:streamGenerateContent", types.RelayFormatGemini, constant.ChannelTypeGemini
				if tc.nonstream {
					path = "/v1beta/models/BUFFER_TEST:generateContent"
				}
				prefix = "data: {\"responseId\":\"resp_success\",\"modelVersion\":\"BUFFER_TEST\",\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"recovered-content\"}]}}]}\n\n"
				terminal = "data: {\"responseId\":\"resp_success\",\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":2,\"candidatesTokenCount\":1,\"totalTokenCount\":3}}\n\n"
				successJSON = "{\"responseId\":\"resp_success\",\"modelVersion\":\"BUFFER_TEST\",\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"recovered-content\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":2,\"candidatesTokenCount\":1,\"totalTokenCount\":3}}"
			}
			if tc.fault == "incomplete" {
				terminal = "data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_success\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}}\n\n"
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := int(attempts.Add(1))
				key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				if tc.protocol == "claude" {
					key = r.Header.Get("X-Api-Key")
				} else if tc.protocol == "gemini" {
					key = r.URL.Query().Get("key")
					if key == "" {
						key = r.Header.Get("X-Goog-Api-Key")
					}
				}
				keysMu.Lock()
				keys = append(keys, key)
				keysMu.Unlock()
				assert.Empty(t, strings.ReplaceAll(response.body(), ": PING\n\n", ""), "only heartbeats may reach the client before completion")
				var token model.Token
				assert.NoError(t, db.First(&token, 1).Error)
				if n == 1 {
					reservedQuota = token.RemainQuota
					assert.Less(t, reservedQuota, initialQuota, "reserve before sending upstream")
				}
				assert.Equal(t, reservedQuota, token.RemainQuota, "retry keeps the original reservation, without partial settlement")
				var consumed int64
				assert.NoError(t, db.Model(&model.Log{}).Where("type = ?", model.LogTypeConsume).Count(&consumed).Error)
				assert.Zero(t, consumed, "no consumption before final delivery")
				if tc.fault == "cancel" {
					cancel()
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if tc.nonstream {
					w.Header().Set("Content-Type", "application/json")
				}
				if (tc.success && n == tc.attempts) || tc.fault == "commit" || tc.fault == "short-commit" {
					if tc.nonstream {
						_, _ = io.WriteString(w, successJSON)
					} else {
						_, _ = io.WriteString(w, prefix+terminal)
					}
					return
				}
				if tc.fault == "http-ping" {
					select {
					case <-response.heartbeat:
					case <-r.Context().Done():
						t.Error("heartbeat did not arrive before upstream cancellation")
						return
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = io.WriteString(w, "{\"error\":{\"message\":\"discarded-private-content\",\"type\":\"server_error\",\"code\":\"server_error\"}}")
					return
				}
				if tc.nonstream {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = io.WriteString(w, "{\"error\":{\"message\":\"discarded-private-content\",\"type\":\"server_error\",\"code\":\"server_error\"}}")
					return
				}
				failedPrefix := strings.ReplaceAll(strings.ReplaceAll(prefix, "resp_success", "resp_discarded"), "recovered-content", "discarded-private-content")
				if tc.fault == "metadata" {
					_, _ = io.WriteString(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_discarded\",\"status\":\"in_progress\"}}\n\n")
					return
				}
				_, _ = io.WriteString(w, failedPrefix)
				if tc.fault == "missing-terminal" {
					return
				}
				if tc.protocol == "gemini" {
					_, _ = io.WriteString(w, "data: {\"error\":{\"code\":500,\"message\":\"discarded-private-content\",\"status\":\"INTERNAL\"}}\n\n")
				} else if tc.protocol == "responses-via-chat" {
					_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"discarded-private-content\",\"type\":\"server_error\",\"code\":\"server_error\"}}\n\n")
				} else if tc.protocol == "responses" {
					usage := ""
					if tc.fault == "usage" {
						usage = ",\"usage\":{\"input_tokens\":9000,\"output_tokens\":8000,\"total_tokens\":17000}"
					}
					_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_discarded\",\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"discarded-private-content\"}%s}}\n\n", usage)
				} else {
					_, _ = io.WriteString(w, "data: {\"type\":\"error\",\"error\":{\"type\":\"server_error\",\"code\":\"server_error\",\"message\":\"discarded-private-content\",\"status\":\"INTERNAL\"}}\n\n")
				}
			}))
			defer upstream.Close()
			var first *model.Channel
			for i := range 6 {
				channel := &model.Channel{Name: fmt.Sprintf("buffer-attempt-%d", i+1), Type: channelType, Key: fmt.Sprintf("attempt-%d", i+1), Status: common.ChannelStatusEnabled, Group: "default", Models: "BUFFER_TEST", BaseURL: &upstream.URL, Priority: common.GetPointer(int64(100 - i))}
				if tc.protocol == "responses" {
					channel.Setting = common.GetPointer("{\"protocol_policy\":{\"native\":{\"openai-response\":{\"mode\":\"normalized\",\"stream\":true,\"non_stream\":true}}}}")
				} else if tc.protocol == "responses-via-chat" {
					channel.SetOtherSettings(rootdto.ChannelOtherSettings{AdvancedCustom: &rootdto.AdvancedCustomConfig{Routes: []rootdto.AdvancedCustomRoute{{IncomingPath: "/v1/responses", UpstreamPath: "/v1/chat/completions", Converter: relayconvert.ConverterOpenAIResponsesToOpenAIChat}}}})
				}
				if tc.fault == "skip" && i == 0 {
					channel.ParamOverride = common.GetPointer("{\"operations\":[{\"mode\":\"return_error\",\"value\":{\"message\":\"explicit stop\",\"status_code\":500,\"code\":\"forced_stop\",\"skip_retry\":true}}]}")
				}
				require.NoError(t, db.Create(channel).Error)
				require.NoError(t, channel.AddAbilities(db))
				if first == nil {
					first = channel
				}
			}
			router := gin.New()
			router.POST(path, func(c *gin.Context) {
				for _, key := range []string{"id", "user_id"} {
					c.Set(key, 1)
				}
				for _, key := range []string{"group", "token_group", "user_group"} {
					c.Set(key, "default")
				}
				c.Set(common.RequestIdKey, requestID)
				common.SetContextKey(c, constant.ContextKeyTokenId, 1)
				common.SetContextKey(c, constant.ContextKeyTokenKey, "fixture-token")
				require.Nil(t, middleware.SetupContextForSelectedChannel(c, first, "BUFFER_TEST"))
				Relay(c, format)
			})
			clientBody := fmt.Sprintf("{\"model\":\"BUFFER_TEST\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}],\"max_tokens\":16,\"stream\":%t}", !tc.nonstream)
			if tc.protocol == "responses" || tc.protocol == "responses-via-chat" {
				clientBody = fmt.Sprintf("{\"model\":\"BUFFER_TEST\",\"input\":\"hello\",\"max_output_tokens\":16,\"stream\":%t}", !tc.nonstream)
			} else if tc.protocol == "gemini" {
				clientBody = "{\"contents\":[{\"role\":\"user\",\"parts\":[{\"text\":\"hello\"}]}],\"generationConfig\":{\"maxOutputTokens\":16}}"
			}
			request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(clientBody)).WithContext(requestCtx)
			request.Header.Set("Content-Type", "application/json")
			if tc.fault == "timeout" || tc.fault == "metadata-timeout" || tc.fault == "gated" {
				// In-memory response pipes durably block inside synctest; real socket
				// reads do not, so only these clock/barrier cases replace the transport.
				synctest.Test(t, func(t *testing.T) {
					bubbleCtx, bubbleCancel := context.WithCancel(context.Background())
					defer bubbleCancel()
					request := request.WithContext(bubbleCtx)
					// Prepared-statement wait channels created here must not escape
					// the bubble into later real-database assertions or cleanup.
					if statements, ok := db.ConnPool.(*gorm.PreparedStmtDB); ok {
						defer statements.Reset()
					}
					client := service.GetHttpClient()
					previous := client.Transport
					defer func() { client.Transport = previous }()
					common.SetRelayFirstPayloadTimeout(time.Second)
					ready, release := make(chan struct{}), make(chan struct{})
					client.Transport = legacyRetryTransportFunc(func(r *http.Request) (*http.Response, error) {
						n := int(attempts.Add(1))
						keysMu.Lock()
						keys = append(keys, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
						keysMu.Unlock()
						body := io.NopCloser(strings.NewReader(prefix + terminal))
						if n == 1 {
							reader, writer := io.Pipe()
							body = reader
							go func() {
								defer writer.Close()
								if tc.fault == "gated" {
									_, _ = io.WriteString(writer, prefix)
									close(ready)
									<-release
									_, _ = io.WriteString(writer, terminal)
								} else {
									if tc.fault == "metadata-timeout" {
										_, _ = io.WriteString(writer, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_discarded\",\"status\":\"in_progress\"}}\n\n")
									}
									<-r.Context().Done()
									_ = writer.CloseWithError(r.Context().Err())
								}
							}()
						}
						return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body, Request: r}, nil
					})
					if tc.fault == "gated" {
						done := make(chan struct{})
						go func() { defer close(done); router.ServeHTTP(response, request) }()
						<-ready
						synctest.Wait()
						assert.Empty(t, response.body(), "metadata and delta remain buffered while terminal is withheld")
						var logs []model.Log
						require.NoError(t, db.Where("type = ?", model.LogTypeConsume).Find(&logs).Error)
						assert.Empty(t, logs, "settlement waits for successful delivery")
						close(release)
						<-done
					} else {
						router.ServeHTTP(response, request)
					}
				})
			} else {
				router.ServeHTTP(response, request)
			}
			body := response.body()
			if tc.fault == "http-ping" {
				assert.Contains(t, body, ": PING\n\n")
			}
			assert.Equal(t, int32(tc.attempts), attempts.Load(), body)
			assert.NotContains(t, body, "discarded-private-content")
			assert.NotContains(t, body, "resp_discarded")
			assert.NotContains(t, body, "response.failed")
			keysMu.Lock()
			gotKeys := append([]string(nil), keys...)
			keysMu.Unlock()
			for i, key := range gotKeys {
				assert.Equal(t, fmt.Sprintf("attempt-%d", i+1), key, "retry selects the next channel")
			}
			var logs []model.Log
			require.NoError(t, db.Where("type = ?", model.LogTypeConsume).Find(&logs).Error)
			var user model.User
			var token model.Token
			if tc.success {
				require.Equal(t, 200, response.Code, body)
				if tc.protocol == "responses-via-chat" {
					assert.Contains(t, body, "chatcmpl-"+requestID)
					assert.Contains(t, body, `"delta":"recovered-content"`)
					assert.Equal(t, 1, strings.Count(body, "event: response.output_text.delta\n"))
					assert.Equal(t, 1, strings.Count(body, "event: response.completed\n"))
				} else {
					assert.Contains(t, body, "resp_success")
					assert.Equal(t, 1, strings.Count(body, "recovered-content"), "deliver the successful content exactly once")
				}
				assert.NotContains(t, body, "event: error")
				require.Len(t, logs, 1, "one final consume, not one consume per attempt")
				assert.Positive(t, logs[0].Quota)
				assert.Equal(t, 2, logs[0].PromptTokens)
				assert.Equal(t, 1, logs[0].CompletionTokens)
				require.NoError(t, db.First(&user, 1).Error)
				require.NoError(t, db.First(&token, 1).Error)
				assert.Equal(t, initialQuota-logs[0].Quota, user.Quota)
				assert.Equal(t, user.Quota, token.RemainQuota)
				assert.Zero(t, refundWrites.Load())
				if tc.protocol == "responses" && !tc.nonstream {
					assert.Equal(t, 1, strings.Count(body, "event: response.created"))
					if tc.fault == "incomplete" {
						assert.Equal(t, 1, strings.Count(body, "event: response.incomplete"))
					} else {
						assert.Equal(t, 1, strings.Count(body, "event: response.completed"))
					}
				}
			} else {
				assert.Empty(t, logs, "discarded candidates and failed commits have no consumption")
				if tc.fault == "failed" {
					var failures []model.Log
					require.NoError(t, db.Where("type = ?", model.LogTypeError).Order("id").Find(&failures).Error)
					require.Len(t, failures, tc.attempts+1)
					for i, failure := range failures {
						var details map[string]any
						require.NoError(t, common.UnmarshalJsonStr(failure.Other, &details))
						assert.Equal(t, path, details["request_path"])
						if i < tc.attempts {
							assert.True(t, failure.IsIntermediate)
							assert.NotContains(t, details, "stream_status")
							continue
						}
						assert.False(t, failure.IsIntermediate)
						stream, ok := details["stream_status"].(map[string]any)
						require.True(t, ok)
						assert.Equal(t, "error", stream["status"])
						assert.Equal(t, "failed", stream["terminal_status"])
						assert.Equal(t, true, stream["app_http_committed"])
						assert.Equal(t, true, stream["error_frame_written"])
						assert.Equal(t, false, stream["client_payload_committed"])
						assert.NotContains(t, stream, "end_error")
					}
				}
				// Read actual balances after notified token writes; never sleep/poll.
				deadline := time.NewTimer(3 * time.Second)
				defer deadline.Stop()
				for {
					require.NoError(t, db.First(&user, 1).Error)
					require.NoError(t, db.First(&token, 1).Error)
					if user.Quota == initialQuota && token.RemainQuota == initialQuota {
						break
					}
					select {
					case <-updates:
					case <-deadline.C:
						t.Fatalf("final failure did not refund reservation: user=%d token=%d used=%d reserved=%d refund_writes=%d", user.Quota, token.RemainQuota, token.UsedQuota, reservedAmount.Load(), refundWrites.Load())
					}
				}
				assert.Equal(t, int32(1), refundWrites.Load(), "refund the reservation exactly once")
				if tc.fault == "commit" || tc.fault == "short-commit" {
					assert.Equal(t, int32(1), response.writes.Load(), "do not append another error to a failed client transport")
				}
				if tc.fault == "cancel" || tc.fault == "commit" {
					assert.Empty(t, body)
				} else if tc.fault == "short-commit" {
					assert.Len(t, body, 1)
					assert.NotContains(t, body, "discarded-private-content")
				} else {
					assert.Contains(t, body, "mapped final error")
					if tc.fault == "skip" {
						assert.NotContains(t, body, "event: error\n")
					} else {
						assert.Equal(t, 1, strings.Count(body, "event: error\n"), "only the final gateway error reaches the client")
					}
				}
			}
		})
	}
}

// bufferedAttemptResponseWriter observes actual client writes, including a real
// commit-time socket-style failure; it never marks relay state on its own.
type bufferedAttemptResponseWriter struct {
	*httptest.ResponseRecorder
	mu        sync.Mutex
	writes    atomic.Int32
	heartbeat chan struct{}
	fail      bool
	short     bool
}

func (w *bufferedAttemptResponseWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes.Add(1)
	if string(data) == ": PING\n\n" {
		select {
		case w.heartbeat <- struct{}{}:
		default:
		}
	}
	if w.fail {
		return 0, io.ErrClosedPipe
	}
	if w.short && len(data) > 1 {
		return w.ResponseRecorder.Write(data[:1])
	}
	return w.ResponseRecorder.Write(data)
}

func (w *bufferedAttemptResponseWriter) WriteString(data string) (int, error) {
	return w.Write([]byte(data))
}

func (w *bufferedAttemptResponseWriter) body() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Body.String()
}
