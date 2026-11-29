package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFirstAttemptRetainsMultiKeyMetadata protects the original first-attempt classification regression.
func TestFirstAttemptRetainsMultiKeyMetadata(t *testing.T) {
	old := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticDisableChannelEnabled = old })
	for _, status := range []int{401, 429} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		channel := &model.Channel{Id: 75, Key: "KEY_A\nKEY_B", AutoBan: common.GetPointer(1), ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2}}
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		require.Nil(t, middleware.SetupContextForSelectedChannel(c, channel, "MODEL_X"))
		firstKey := common.GetContextKeyString(c, constant.ContextKeyChannelKey)
		selected, err := getChannel(c, &relaycommon.RelayInfo{}, &service.RetryParam{})
		require.Nil(t, err)
		require.True(t, selected.ChannelInfo.IsMultiKey)
		assert.Equal(t, firstKey, common.GetContextKeyString(c, constant.ContextKeyChannelKey))
		upstream := types.NewErrorWithStatusCode(errors.New("upstream failure"), types.ErrorCodeBadResponse, status, types.ErrOptionWithUpstreamStatusCode(status))
		action, _ := service.ClassifyMultiKeyFailure(selected, upstream)
		assert.NotEqual(t, service.MultiKeyFailureNone, action)
	}
}

// TestMultiKeyRelayHTTP exercises first-attempt isolation through the actual HTTP relay.
func TestMultiKeyRelayHTTP(t *testing.T) {
	for _, status := range []int{401, 403, 429} {
		modes := []constant.MultiKeyMode{constant.MultiKeyModeRandom, constant.MultiKeyModePolling}
		if status == http.StatusForbidden {
			modes = []constant.MultiKeyMode{constant.MultiKeyModePolling}
		}
		for _, mode := range modes {
			for _, retries := range []int{0, 2} {
				t.Run(fmt.Sprintf("%d/%s/retries=%d", status, mode, retries), func(t *testing.T) {
					oldDB, oldLogDB := model.DB, model.LOG_DB
					oldRedis, oldRedisEnabled := common.RDB, common.RedisEnabled
					oldRetry, oldAuto, oldMemory := common.RetryTimes, common.AutomaticDisableChannelEnabled, common.MemoryCacheEnabled
					oldRatio := ratio_setting.ModelRatio2JSONString()
					db := setupModelListControllerTestDB(t)
					require.NoError(t, db.AutoMigrate(&model.Log{}))
					require.NoError(t, db.Create(&model.User{Id: 1, Username: "fixture", Role: common.RoleRootUser, Quota: 1000000, Status: common.UserStatusEnabled, Group: "default"}).Error)
					server, err := miniredis.Run()
					require.NoError(t, err)
					common.RDB = redis.NewClient(&redis.Options{Addr: server.Addr()})
					client := common.RDB
					common.RedisEnabled = true
					common.AutomaticDisableChannelEnabled = true
					common.RetryTimes = retries
					common.MemoryCacheEnabled = false
					t.Cleanup(func() {
						_ = client.Close()
						server.Close()
						model.DB = oldDB
						model.LOG_DB = oldLogDB
						common.RDB = oldRedis
						common.RedisEnabled = oldRedisEnabled
						common.RetryTimes = oldRetry
						common.AutomaticDisableChannelEnabled = oldAuto
						common.MemoryCacheEnabled = oldMemory
						require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(oldRatio))
					})
					require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"MODEL_X":0}`))
					service.InitHttpClient()
					var mu sync.Mutex
					var attempts []string
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						key := r.Header.Get("Authorization")
						mu.Lock()
						attempts = append(attempts, key)
						mu.Unlock()
						w.Header().Set("Content-Type", "application/json")
						if status == http.StatusForbidden && key == "Bearer KEY_B" {
							_, _ = io.WriteString(w, `{"id":"chatcmpl-test","model":"MODEL_X","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
							return
						}
						w.WriteHeader(status)
						message := "invalid credential"
						errorType := "rate_limit_error"
						switch status {
						case http.StatusForbidden:
							message = "Your current subscription does not have access to Kimi Code right now."
							errorType = "permission_error"
						case http.StatusTooManyRequests:
							message = "quota exceeded"
						}
						_, _ = io.WriteString(w, fmt.Sprintf(`{"error":{"message":%q,"type":%q}}`, message, errorType))
					}))
					defer upstream.Close()
					channel := &model.Channel{Type: constant.ChannelTypeOpenAI, Name: "http-fixture", Key: "KEY_A\nKEY_B", Status: 1, AutoBan: common.GetPointer(1), BaseURL: &upstream.URL, Group: "default", Models: "MODEL_X", ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: mode}}
					if status == http.StatusForbidden {
						override, err := common.Marshal(finalErrorOverrideForTest("public error", http.StatusServiceUnavailable, "model_unavailable"))
						require.NoError(t, err)
						channel.ParamOverride = common.GetPointer(string(override))
					}
					require.NoError(t, db.Create(channel).Error)
					require.NoError(t, db.Create(&model.Ability{Group: "default", Model: "MODEL_X", ChannelId: channel.Id, Enabled: true}).Error)
					router := gin.New()
					router.POST("/v1/chat/completions", func(c *gin.Context) {
						c.Set("id", 1)
						c.Set("user_id", 1)
						c.Set("group", "default")
						c.Set("token_group", "default")
						c.Set("user_group", "default")
						if apiErr := middleware.SetupContextForSelectedChannel(c, channel, "MODEL_X"); apiErr != nil {
							c.Status(503)
							return
						}
						Relay(c, types.RelayFormatOpenAI)
					})
					gateway := httptest.NewServer(router)
					defer gateway.Close()
					send := func() (int, string) {
						response, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"MODEL_X","messages":[{"role":"user","content":"hello"}],"max_tokens":1}`))
						require.NoError(t, err)
						defer response.Body.Close()
						body, err := io.ReadAll(response.Body)
						require.NoError(t, err)
						return response.StatusCode, string(body)
					}
					responseStatus, body := send()
					mu.Lock()
					got := append([]string(nil), attempts...)
					mu.Unlock()
					expected := 1
					if retries > 0 {
						expected = 2
					}
					if status == http.StatusForbidden {
						wantKeys := []string{"Bearer KEY_A"}
						wantStatus := http.StatusServiceUnavailable
						if retries > 0 {
							wantKeys = append(wantKeys, "Bearer KEY_B")
							wantStatus = http.StatusOK
						}
						assert.Equal(t, wantKeys, got, body)
						assert.Equal(t, wantStatus, responseStatus, body)

						w := httptest.NewRecorder()
						c, _ := gin.CreateTestContext(w)
						c.Set("role", common.RoleRootUser)
						c.Request = httptest.NewRequest(http.MethodPost, "/api/channel/multi_key", strings.NewReader(fmt.Sprintf(`{"channel_id":%d,"action":"get_key_status"}`, channel.Id)))
						ManageMultiKeys(c)
						var management struct {
							Success bool                   `json:"success"`
							Data    MultiKeyStatusResponse `json:"data"`
						}
						require.NoError(t, common.Unmarshal(w.Body.Bytes(), &management))
						require.True(t, management.Success, w.Body.String())
						assert.Equal(t, 1, management.Data.EnabledCount)
						assert.Equal(t, 1, management.Data.TemporaryDisabledCount)
						assert.Contains(t, service.LoadMultiKeyTemporaryDisableInfo(channel), 0)
						responseStatus, body = send()
						assert.Equal(t, http.StatusOK, responseStatus, body)
						mu.Lock()
						got = append([]string(nil), attempts...)
						mu.Unlock()
						assert.Equal(t, append(wantKeys, "Bearer KEY_B"), got)

						if retries == 0 {
							require.True(t, service.ClearMultiKeyTemporaryDisable(channel.Id, "KEY_A"))
							manual := testChannel(context.Background(), channel, 1, channelTestOptions{keyIndex: common.GetPointer(0)})
							require.NotNil(t, manual.newAPIError)
							assert.Equal(t, http.StatusServiceUnavailable, manual.newAPIError.StatusCode)
							assert.Equal(t, http.StatusForbidden, manual.upstreamStatus)
							assert.Empty(t, service.LoadMultiKeyCooldowns(channel.Id, "KEY_A"))

							summary := performOneChannelTest(context.Background(), channelTestTarget{channel: channel}, 1, true, time.Hour.Milliseconds())
							assert.Equal(t, 1, summary.Failed)
							cooldowns := service.LoadMultiKeyCooldowns(channel.Id, "KEY_A")
							require.Len(t, cooldowns, 1)
							assert.Equal(t, http.StatusForbidden, cooldowns[0].StatusCode)
							assert.Empty(t, service.LoadMultiKeyCooldowns(channel.Id, "KEY_B"))
						}
						return
					}
					assert.NotEqual(t, http.StatusOK, responseStatus, body)
					require.Len(t, got, expected, string(body))
					if len(got) == 2 {
						assert.NotEqual(t, got[0], got[1])
					}
					if status == 429 {
						cooldownCount := 0
						for _, key := range []string{"KEY_A", "KEY_B"} {
							cooldownCount += len(service.LoadMultiKeyCooldowns(channel.Id, key))
						}
						assert.Equal(t, expected, cooldownCount, "even zero retries must isolate the first failed key and model")
					} else {
						loaded, err := model.GetChannelById(channel.Id, true)
						require.NoError(t, err)
						assert.Len(t, loaded.ChannelInfo.MultiKeyStatusList, expected)
					}
				})
			}
		}
	}
}
