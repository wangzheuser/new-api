package controller

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMultiKeyManagement(t *testing.T) {
	previousDB, previousLogDB := model.DB, model.LOG_DB
	previousType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
	previousMaster, previousCache, previousRedis, previousSQLite := common.IsMasterNode, common.MemoryCacheEnabled, common.RedisEnabled, common.SQLitePath
	t.Cleanup(func() {
		model.DB, model.LOG_DB = previousDB, previousLogDB
		common.SetDatabaseTypes(previousType, previousLogType)
		common.IsMasterNode, common.MemoryCacheEnabled, common.RedisEnabled, common.SQLitePath = previousMaster, previousCache, previousRedis, previousSQLite
	})
	t.Setenv("SQL_DSN", os.Getenv("TEST_CHANNEL_SQL_DSN"))
	t.Setenv("LOG_SQL_DSN", "")
	common.IsMasterNode, common.MemoryCacheEnabled, common.RedisEnabled = false, false, false
	common.SQLitePath = filepath.Join(t.TempDir(), "channel.db")
	require.NoError(t, model.InitDB())
	database := model.DB
	sqlDB, err := database.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	model.LOG_DB = database
	common.SetLogDatabaseType(common.MainDatabaseType())
	require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.User{}, &model.Log{}, &model.AuditLog{}))
	root := &model.User{Username: "multi-key-review-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", Quota: 1_000_000}
	require.NoError(t, database.Create(root).Error)
	t.Cleanup(func() { require.NoError(t, database.Unscoped().Delete(root).Error) })
	versionQuery := "SELECT VERSION()"
	if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		versionQuery = "SELECT sqlite_version()"
	}
	var version string
	require.NoError(t, database.Raw(versionQuery).Scan(&version).Error)
	t.Logf("database=%s version=%s", common.MainDatabaseType(), version)

	t.Run("concurrent actions and pool changes", func(t *testing.T) {
		ch := &model.Channel{Name: t.Name(), Type: 1, Key: "A\nB\nC\nD\nE\nF\nG\nH\nI\nJ\nK\nL\nM\nN\nO\nP",
			Status: common.ChannelStatusEnabled, Models: "test-model", Group: "default",
			ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 16, MultiKeyMode: constant.MultiKeyModePolling, KeyConcurrencyLimit: 7}}
		require.NoError(t, ch.Insert())
		t.Cleanup(func() { require.NoError(t, ch.Delete()) })
		newRequest := func(handler gin.HandlerFunc, method, path, body string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Set("id", root.Id)
			c.Set("role", common.RoleRootUser)
			c.Request = httptest.NewRequest(method, path, strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			handler(c)
			return w
		}
		type response struct {
			Success bool   `json:"success"`
			Error   string `json:"error_code"`
			Data    struct {
				multiKeyManageResult
				KeyCount       int    `json:"key_count"`
				KeyPoolVersion string `json:"key_pool_version"`
			} `json:"data"`
		}
		parse := func(w *httptest.ResponseRecorder) response {
			t.Helper()
			var result response
			require.NoError(t, common.Unmarshal(w.Body.Bytes(), &result))
			return result
		}
		manage := func(action, fields string) *httptest.ResponseRecorder {
			return newRequest(ManageMultiKeys, "POST", "/api/channel/multi_key/manage",
				fmt.Sprintf(`{"channel_id":%d,"action":%q%s}`, ch.Id, action, fields))
		}
		load := func() *model.Channel {
			t.Helper()
			channel, err := model.GetChannelById(ch.Id, true)
			require.NoError(t, err)
			return channel
		}
		update := func(body string) response {
			t.Helper()
			return parse(newRequest(UpdateChannel, http.MethodPut, "/api/channel/", body))
		}
		assert.Equal(t, 7, load().ChannelInfo.KeyConcurrencyLimit)
		require.True(t, update(fmt.Sprintf(`{"id":%d,"channel_info":{"key_concurrency_limit":9,"is_multi_key":false,"multi_key_size":999,"multi_key_status_list":{},"multi_key_mode":"invalid"}}`, ch.Id)).Success)
		saved := load()
		assert.Equal(t, 9, saved.ChannelInfo.KeyConcurrencyLimit)
		assert.True(t, saved.ChannelInfo.IsMultiKey)
		for _, invalidLimit := range []string{"-1", "1000001", "1.5"} {
			result := update(fmt.Sprintf(`{"id":%d,"channel_info":{"key_concurrency_limit":%s}}`, ch.Id, invalidLimit))
			assert.False(t, result.Success, "invalid update value %s must fail", invalidLimit)
			assert.Equal(t, 9, load().ChannelInfo.KeyConcurrencyLimit)
		}
		assert.Equal(t, 16, saved.ChannelInfo.MultiKeySize)
		assert.Equal(t, constant.MultiKeyModePolling, saved.ChannelInfo.MultiKeyMode)
		assert.Empty(t, saved.ChannelInfo.MultiKeyStatusList)
		assert.Empty(t, saved.ChannelInfo.MultiKeyDisabledReason)
		assert.Empty(t, saved.ChannelInfo.MultiKeyDisabledTime)
		list := parse(manage("get_key_status", `,"page":2,"page_size":10`))
		require.True(t, list.Success)
		assert.Equal(t, 16, list.Data.KeyCount)
		require.NotEmpty(t, list.Data.KeyPoolVersion)
		versionField := fmt.Sprintf(`,"key_pool_version":%q`, list.Data.KeyPoolVersion)

		batch := parse(manage("disable_keys", versionField+`,"key_indexes":[1,9,13,1]`))
		require.True(t, batch.Success)
		assert.Equal(t, multiKeyManageResult{Requested: 3, Changed: 3}, batch.Data.multiKeyManageResult)
		assert.Len(t, load().ChannelInfo.MultiKeyStatusList, 3)
		require.False(t, parse(manage("enable_keys", versionField+`,"key_indexes":[1,16]`)).Success)
		assert.Len(t, load().ChannelInfo.MultiKeyStatusList, 3)
		batch = parse(manage("enable_keys", versionField+`,"key_indexes":[1,9,13]`))
		require.True(t, batch.Success)
		assert.Equal(t, multiKeyManageResult{Requested: 3, Changed: 3}, batch.Data.multiKeyManageResult)
		assert.Empty(t, load().ChannelInfo.MultiKeyStatusList)

		var group sync.WaitGroup
		writes := make(chan *httptest.ResponseRecorder, 3)
		start := make(chan struct{})
		for _, index := range []int{1, 9, 13} {
			group.Go(func() {
				<-start
				writes <- manage("disable_key", fmt.Sprintf(`,"key_index":%d`, index))
			})
		}
		close(start)
		group.Wait()
		close(writes)
		for w := range writes {
			require.True(t, parse(w).Success, w.Body.String())
		}
		assert.Equal(t, map[int]int{1: 2, 9: 2, 13: 2}, load().ChannelInfo.MultiKeyStatusList)
		// An in-flight poll must skip the now-disabled key and keep its metadata.
		exclusions := map[int]struct{}{0: {}}
		_, index, selectionErr := ch.GetNextEnabledKeyExcluding(exclusions)
		require.Nil(t, selectionErr)
		assert.Equal(t, 2, index)
		assert.Equal(t, "manual operation", load().ChannelInfo.MultiKeyDisabledReason[1])

		require.True(t, parse(manage("delete_key", versionField+`,"key_index":0`)).Success)
		stale := parse(manage("enable_key", versionField+`,"key_index":1`))
		require.False(t, stale.Success)
		assert.Equal(t, "key_pool_changed", stale.Error)
		staleTest := parse(newRequest(func(c *gin.Context) {
			c.AddParam("id", fmt.Sprint(ch.Id))
			TestChannel(c)
		}, "GET", "/api/channel/test?key_index=1&key_pool_version="+list.Data.KeyPoolVersion, ""))
		assert.False(t, staleTest.Success)
		assert.Equal(t, "key_pool_changed", staleTest.Error)
		stalePromptTest := parse(newRequest(func(c *gin.Context) {
			c.AddParam("id", fmt.Sprint(ch.Id))
			TestChannelConnectionPrompt(c)
		}, http.MethodPost, fmt.Sprintf("/api/channel/test/%d/connection", ch.Id),
			fmt.Sprintf(`{"model":"test-model","user_prompt":"hi","key_index":0,"key_pool_version":%q}`, list.Data.KeyPoolVersion)))
		assert.False(t, stalePromptTest.Success)
		assert.Equal(t, "key_pool_changed", stalePromptTest.Error)
		saved = load()
		assert.Equal(t, "B", saved.GetKeys()[0])
		assert.Equal(t, common.ChannelStatusManuallyDisabled, saved.ChannelInfo.MultiKeyStatusList[0])
		assert.Equal(t, "manual operation", saved.ChannelInfo.MultiKeyDisabledReason[0])
		assert.Positive(t, saved.ChannelInfo.MultiKeyDisabledTime[0])

		appends := make(chan *httptest.ResponseRecorder, 2)
		start = make(chan struct{})
		for _, key := range []string{"Q", "R"} {
			group.Go(func() {
				<-start
				appends <- newRequest(UpdateChannel, "PUT", "/api/channel/",
					fmt.Sprintf(`{"id":%d,"key_mode":"append","key":%q}`, ch.Id, key))
			})
		}
		close(start)
		group.Wait()
		close(appends)
		for w := range appends {
			require.True(t, parse(w).Success, w.Body.String())
		}
		saved = load()
		require.Len(t, saved.GetKeys(), 17)
		assert.NotContains(t, saved.GetKeys(), "A")
		assert.ElementsMatch(t, []string{"Q", "R"}, saved.GetKeys()[15:])
		assert.Equal(t, 9, saved.ChannelInfo.KeyConcurrencyLimit, "key append without the nested field preserves the limit")
		require.True(t, model.UpdateChannelStatus(ch.Id, "C", common.ChannelStatusAutoDisabled, "expired"))
		require.True(t, parse(manage("disable_key", `,"key_index":1`)).Success)
		assert.False(t, model.RecoverAutoDisabledChannel(ch.Id, "C"))
		assert.Equal(t, common.ChannelStatusManuallyDisabled, load().ChannelInfo.MultiKeyStatusList[1])

		require.True(t, parse(manage("enable_all_keys", "")).Success)
		for _, key := range load().GetKeys() {
			require.True(t, model.UpdateChannelStatus(ch.Id, key, common.ChannelStatusAutoDisabled, "expired"))
		}
		require.False(t, parse(manage("delete_disabled_keys", "")).Success)
		saved = load()
		assert.Len(t, saved.GetKeys(), 17)
		assert.Len(t, saved.ChannelInfo.MultiKeyStatusList, 17)
		assert.Equal(t, common.ChannelStatusAutoDisabled, saved.Status)
		var ability model.Ability
		require.NoError(t, database.Where("channel_id = ?", ch.Id).First(&ability).Error)
		assert.False(t, ability.Enabled)
		var rejectedAudit model.AuditLog
		require.NoError(t, database.Where("action = ? AND success = ?", "channel.multi_key_manage", false).Last(&rejectedAudit).Error)
		assert.False(t, rejectedAudit.Success)
		assert.Equal(t, 9, load().ChannelInfo.KeyConcurrencyLimit, "automatic status changes retain the configured limit")

		require.True(t, update(fmt.Sprintf(`{"id":%d,"key_mode":"append","key":"S","channel_info":{"key_concurrency_limit":0}}`, ch.Id)).Success)
		saved = load()
		assert.Equal(t, 0, saved.ChannelInfo.KeyConcurrencyLimit, "explicit zero clears the limit during a key edit")
		assert.Contains(t, saved.GetKeys(), "S")
		assert.True(t, saved.ChannelInfo.IsMultiKey)
		assert.Equal(t, constant.MultiKeyModePolling, saved.ChannelInfo.MultiKeyMode)

		require.True(t, update(fmt.Sprintf(`{"id":%d,"key_mode":"replace","key":"T\nU","channel_info":{"key_concurrency_limit":1000000,"is_multi_key":false,"multi_key_size":999}}`, ch.Id)).Success)
		saved = load()
		assert.Equal(t, []string{"T", "U"}, saved.GetKeys())
		assert.Equal(t, maxKeyConcurrencyLimit, saved.ChannelInfo.KeyConcurrencyLimit)
		assert.True(t, saved.ChannelInfo.IsMultiKey)
		assert.Equal(t, 2, saved.ChannelInfo.MultiKeySize)
		require.True(t, model.UpdateChannelStatus(ch.Id, "T", common.ChannelStatusAutoDisabled, "expired"))
		assert.Equal(t, maxKeyConcurrencyLimit, load().ChannelInfo.KeyConcurrencyLimit, "status updates retain the configured limit")
		require.True(t, update(fmt.Sprintf(`{"id":%d,"name":"updated"}`, ch.Id)).Success)
		assert.Equal(t, maxKeyConcurrencyLimit, load().ChannelInfo.KeyConcurrencyLimit, "omitted nested field preserves the limit")

		legacy := &model.Channel{Name: t.Name() + "-legacy", Type: 1, Key: "LEGACY", Status: common.ChannelStatusEnabled, Models: "test-model", Group: "default"}
		require.NoError(t, legacy.Insert())
		t.Cleanup(func() { require.NoError(t, legacy.Delete()) })
		loadedLegacy, err := model.GetChannelById(legacy.Id, true)
		require.NoError(t, err)
		assert.Zero(t, loadedLegacy.ChannelInfo.KeyConcurrencyLimit, "legacy JSON without the field defaults to unlimited")
		require.True(t, update(fmt.Sprintf(`{"id":%d,"channel_info":{"key_concurrency_limit":7}}`, legacy.Id)).Success)
		require.True(t, update(fmt.Sprintf(`{"id":%d,"channel_info":{"key_concurrency_limit":0}}`, legacy.Id)).Success)
		loadedLegacy, err = model.GetChannelById(legacy.Id, true)
		require.NoError(t, err)
		assert.Zero(t, loadedLegacy.ChannelInfo.KeyConcurrencyLimit, "single-key zero is persisted even when ChannelInfo has no other fields")
	})

	t.Run("connection test uses configured request and selected key", func(t *testing.T) {
		oldModelPrice := ratio_setting.ModelPrice2JSONString()
		t.Cleanup(func() {
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(oldModelPrice))
		})
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{"test-model":0.01}`))
		type capturedRequest struct {
			path          string
			authorization string
			body          []byte
		}
		captured := make(chan capturedRequest, 1)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			captured <- capturedRequest{
				path:          r.URL.Path,
				authorization: r.Header.Get("Authorization"),
				body:          body,
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chatcmpl-test","object":"chat.completion","created":1,"model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
		}))
		defer upstream.Close()

		baseURL := upstream.URL
		channel := &model.Channel{
			Name: t.Name(), Type: constant.ChannelTypeOpenAI,
			Key: "unused-key\nselected-key", Status: common.ChannelStatusEnabled,
			BaseURL: &baseURL, Models: "test-model", Group: "default",
			ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling},
		}
		require.NoError(t, channel.Insert())
		t.Cleanup(func() { require.NoError(t, channel.Delete()) })

		body := fmt.Sprintf(`{"model":"test-model","user_prompt":"verify selected key","endpoint_type":"openai","stream":false,"key_index":1,"key_pool_version":%q}`, channel.KeyPoolVersion())
		response := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(response)
		c.Set("id", root.Id)
		c.Set("role", common.RoleRootUser)
		c.AddParam("id", fmt.Sprint(channel.Id))
		c.Request = httptest.NewRequest(http.MethodPost, "/api/channel/test/connection", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		TestChannelConnectionPrompt(c)

		var result struct {
			Success        bool   `json:"success"`
			Message        string `json:"message"`
			KeyIndex       int    `json:"key_index"`
			KeyPoolVersion string `json:"key_pool_version"`
			Classification string `json:"classification"`
		}
		require.Equal(t, http.StatusOK, response.Code)
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
		require.True(t, result.Success, response.Body.String())
		assert.Equal(t, 1, result.KeyIndex)
		assert.Equal(t, channel.KeyPoolVersion(), result.KeyPoolVersion)
		assert.Equal(t, "available", result.Classification)
		var unchangedRoot model.User
		require.NoError(t, database.First(&unchangedRoot, root.Id).Error)
		assert.Equal(t, root.Quota, unchangedRoot.Quota)
		assert.Zero(t, unchangedRoot.UsedQuota)

		request := <-captured
		assert.Equal(t, "/v1/chat/completions", request.path)
		assert.Equal(t, "Bearer selected-key", request.authorization)
		var payload struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		require.NoError(t, common.Unmarshal(request.body, &payload))
		assert.Equal(t, "test-model", payload.Model)
		require.Len(t, payload.Messages, 1)
		assert.Equal(t, "verify selected key", payload.Messages[0].Content)
	})

	for _, cacheEnabled := range []bool{false, true} {
		for _, action := range []string{"enable_key", "enable_all_keys"} {
			for _, tc := range []struct {
				name           string
				initialStatus  int
				manualOverride string
				wantStatus     int
			}{
				{name: "key exhaustion restores", initialStatus: common.ChannelStatusEnabled, wantStatus: common.ChannelStatusEnabled},
				{name: "manual disable is preserved", initialStatus: common.ChannelStatusManuallyDisabled, wantStatus: common.ChannelStatusManuallyDisabled},
				{name: "manual disable after exhaustion is preserved", initialStatus: common.ChannelStatusEnabled, manualOverride: "status", wantStatus: common.ChannelStatusManuallyDisabled},
				{name: "tag disable after exhaustion is preserved", initialStatus: common.ChannelStatusEnabled, manualOverride: "tag", wantStatus: common.ChannelStatusManuallyDisabled},
			} {
				t.Run(fmt.Sprintf("cache=%t/%s/%s", cacheEnabled, action, tc.name), func(t *testing.T) {
					common.MemoryCacheEnabled = cacheEnabled
					tag := t.Name()
					channel := &model.Channel{Name: t.Name(), Type: 1, Key: "key-one\nkey-two", Status: tc.initialStatus, Models: "test-model", Group: "default", Tag: &tag,
						ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyStatusList: map[int]int{1: common.ChannelStatusManuallyDisabled}},
					}
					require.NoError(t, channel.Insert())
					t.Cleanup(func() {
						require.NoError(t, channel.Delete())
						model.InitChannelCache()
					})
					for _, operation := range []string{"disable_key", action} {
						if operation == action {
							if tc.manualOverride == "status" {
								model.UpdateChannelStatus(channel.Id, "", common.ChannelStatusManuallyDisabled, "manual operation")
							} else if tc.manualOverride == "tag" {
								require.NoError(t, model.DisableChannelByTag(tag))
							}
						}
						payload, err := common.Marshal(MultiKeyManageRequest{ChannelId: channel.Id, Action: operation, KeyIndex: common.GetPointer(0)})
						require.NoError(t, err)
						recorder := httptest.NewRecorder()
						c, _ := gin.CreateTestContext(recorder)
						c.Set("id", root.Id)
						c.Set("role", common.RoleRootUser)
						c.Request = httptest.NewRequest(http.MethodPost, "/api/channel/multi_key", bytes.NewReader(payload))
						c.Request.Header.Set("Content-Type", "application/json")
						ManageMultiKeys(c)
						var result struct {
							Success bool `json:"success"`
						}
						require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &result))
						require.True(t, result.Success, recorder.Body.String())
					}
					loaded, err := model.GetChannelById(channel.Id, true)
					require.NoError(t, err)
					assert.Equal(t, tc.wantStatus, loaded.Status)
					assert.NotContains(t, loaded.ChannelInfo.MultiKeyStatusList, 0)
					assert.NotContains(t, loaded.ChannelInfo.MultiKeyDisabledReason, 0)
					assert.NotContains(t, loaded.ChannelInfo.MultiKeyDisabledTime, 0)
					var ability model.Ability
					require.NoError(t, database.Where("channel_id = ?", channel.Id).First(&ability).Error)
					assert.Equal(t, tc.wantStatus == common.ChannelStatusEnabled, ability.Enabled)
				})
			}
		}
	}
}
