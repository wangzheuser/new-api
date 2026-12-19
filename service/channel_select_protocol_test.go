package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// setupChannelSelectProtocolTestDB creates isolated channel and ability fixtures.
func setupChannelSelectProtocolTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	previousDB := model.DB
	previousLogDB := model.LOG_DB
	previousMemoryCache := common.MemoryCacheEnabled
	previousMainDatabaseType := common.MainDatabaseType()
	previousLogDatabaseType := common.LogDatabaseType()
	dsn := fmt.Sprintf("file:channel-select-protocol-%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}))
	model.DB = db
	common.MemoryCacheEnabled = false
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	t.Cleanup(func() {
		model.DB = previousDB
		model.LOG_DB = previousLogDB
		common.MemoryCacheEnabled = previousMemoryCache
		common.SetMainDatabaseType(previousMainDatabaseType)
		common.SetLogDatabaseType(previousLogDatabaseType)
		sqlDB, dbErr := db.DB()
		if dbErr == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

// createProtocolSelectionChannel inserts one deterministic routing candidate.
func createProtocolSelectionChannel(t *testing.T, db *gorm.DB, name string, priority int64, endpointType constant.EndpointType) *model.Channel {
	t.Helper()
	channel := &model.Channel{
		Type:        constant.ChannelTypeOpenAI,
		Key:         "TOKEN",
		Status:      common.ChannelStatusEnabled,
		Name:        name,
		Models:      "MODEL_X",
		Group:       "vip",
		Priority:    &priority,
		Weight:      common.GetPointer(uint(100)),
		CreatedTime: common.GetTimestamp(),
	}
	channel.SetSetting(dto.ChannelSettings{ProtocolPolicy: &dto.ChannelProtocolPolicy{
		Native: map[constant.EndpointType]dto.ProtocolCapability{
			endpointType: {NonStream: true, Stream: true},
		},
		AutoConvert: false,
		MaxQuality:  dto.ProtocolConversionQualityFair,
	}})
	require.NoError(t, db.Create(channel).Error)
	require.NoError(t, db.Create(&model.Ability{
		Group:     "vip",
		Model:     "MODEL_X",
		ChannelId: channel.Id,
		Enabled:   true,
		Priority:  &priority,
		Weight:    100,
	}).Error)
	return channel
}

func TestCacheGetRandomSatisfiedChannelTriesRemainingHigherPriorityChannelsFirst(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupChannelSelectAutoGroupsTest(t)
	priorities := []int64{10, 10, 5, 0, -1}
	var reusable *model.Channel
	for i, priority := range priorities {
		reusable = createProtocolSelectionChannel(t, db, fmt.Sprintf("channel-%d", i), priority, constant.EndpointTypeOpenAIResponse)
	}
	excluded := createProtocolSelectionChannel(t, db, "excluded", 100, constant.EndpointTypeOpenAIResponse)

	for _, memoryCacheEnabled := range []bool{false, true} {
		for _, tokenGroup := range []string{"vip", "auto"} {
			for _, history := range []string{"use_channel", "used_channels", "mixed"} {
				t.Run(fmt.Sprintf("memory_cache_%t/%s/%s", memoryCacheEnabled, tokenGroup, history), func(t *testing.T) {
					common.MemoryCacheEnabled = memoryCacheEnabled
					if memoryCacheEnabled {
						model.InitChannelCache()
					}
					ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
					ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
					common.SetContextKey(ctx, constant.ContextKeyTokenAutoGroups, []string{"vip"})
					param := &RetryParam{
						Ctx:                ctx,
						TokenGroup:         tokenGroup,
						ModelName:          "MODEL_X",
						RequestPath:        "/v1/responses",
						Retry:              common.GetPointer(0),
						ExcludedChannelIDs: map[int]struct{}{excluded.Id: {}},
					}
					seen := make(map[int]struct{}, len(priorities))
					for i, expectedPriority := range priorities {
						param.SetRetry(i)
						selected, group, err := CacheGetRandomSatisfiedChannel(param)
						require.NoError(t, err)
						require.NotNil(t, selected)
						require.NotNil(t, selected.Priority)
						assert.Equal(t, "vip", group)
						assert.Equal(t, expectedPriority, *selected.Priority)
						assert.Equal(t, i, param.GetRetry(), "selection must preserve the retry budget")
						_, repeated := seen[selected.Id]
						assert.False(t, repeated, "channel %d was selected more than once", selected.Id)
						seen[selected.Id] = struct{}{}
						if history == "used_channels" || history == "mixed" && i%2 == 0 {
							AppendUsedChannel(ctx, selected.Id)
						} else {
							ctx.Set("use_channel", append(ctx.GetStringSlice("use_channel"), fmt.Sprintf("%d", selected.Id)))
						}
					}
					assert.Len(t, seen, len(priorities))
					assert.Equal(t, map[int]struct{}{excluded.Id: {}}, param.ExcludedChannelIDs, "selection must not mutate caller exclusions")

					param.SetRetry(len(priorities))
					selected, _, err := CacheGetRandomSatisfiedChannel(param)
					require.NoError(t, err)
					assert.Nil(t, selected)

					// Only the channel explicitly marked safe can return; hard exclusions still win.
					param.FallbackChannelIDs = map[int]struct{}{reusable.Id: {}, excluded.Id: {}}
					selected, group, err := CacheGetRandomSatisfiedChannel(param)
					require.NoError(t, err)
					require.NotNil(t, selected)
					assert.Equal(t, reusable.Id, selected.Id)
					assert.Equal(t, "vip", group)
				})
			}
		}
	}
}

func TestCacheGetRandomSatisfiedChannelContextFallbackKeepsRetryPriority(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupChannelSelectProtocolTestDB(t)
	highPriority := createProtocolSelectionChannel(t, db, "fallback-high", 10, constant.EndpointTypeOpenAIResponse)
	createProtocolSelectionChannel(t, db, "fallback-low", 1, constant.EndpointTypeOpenAIResponse)

	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	AppendUsedChannel(ctx, highPriority.Id)
	param := &RetryParam{
		Ctx: ctx, TokenGroup: "vip", ModelName: "MODEL_X", RequestPath: "/v1/responses",
		Retry: common.GetPointer(1), ContextFallbackSourceID: highPriority.Id,
	}

	selected, group, err := CacheGetRandomSatisfiedChannel(param)
	require.NoError(t, err)
	require.NotNil(t, selected)
	assert.Equal(t, "vip", group)
	assert.Equal(t, int64(1), *selected.Priority, "context fallback must retain its priority retry index")
	assert.Equal(t, 1, param.GetRetry(), "context fallback must retain the retry budget")
}

func TestCacheGetRandomSatisfiedChannelWithRouteSkipsHigherPriorityMismatch(t *testing.T) {
	db := setupChannelSelectProtocolTestDB(t)
	highPriority := createProtocolSelectionChannel(t, db, "chat-only", 10, constant.EndpointTypeOpenAI)
	compatible := createProtocolSelectionChannel(t, db, "responses", 1, constant.EndpointTypeOpenAIResponse)

	for _, memoryCacheEnabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("memory_cache_%t", memoryCacheEnabled), func(t *testing.T) {
			common.MemoryCacheEnabled = memoryCacheEnabled
			if memoryCacheEnabled {
				model.InitChannelCache()
			}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			param := &RetryParam{
				Ctx:         ctx,
				TokenGroup:  "vip",
				ModelName:   "MODEL_X",
				RequestPath: "/v1/responses",
				Retry:       common.GetPointer(0),
			}

			selected, plan, group, err := CacheGetRandomSatisfiedChannelWithRoute(param)

			require.NoError(t, err)
			require.NotNil(t, selected)
			assert.Equal(t, "vip", group)
			assert.Equal(t, compatible.Id, selected.Id)
			require.NotNil(t, plan)
			assert.Equal(t, types.ChannelRouteModeNative, plan.RouteMode)
			_, excluded := param.ExcludedChannelIDs[highPriority.Id]
			assert.True(t, excluded)
		})
	}
}

func TestCacheGetRandomSatisfiedChannelWithRouteSkipsTemporarilyDisabledChannel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupChannelSelectProtocolTestDB(t)
	highPriority := createProtocolSelectionChannel(t, db, "temporarily-disabled", 10, constant.EndpointTypeOpenAIResponse)
	available := createProtocolSelectionChannel(t, db, "available", 1, constant.EndpointTypeOpenAIResponse)

	server, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(server.Close)
	previousClient := common.RDB
	previousRedisEnabled := common.RedisEnabled
	previousAutoDisableEnabled := common.AutomaticDisableChannelEnabled
	common.RDB = redis.NewClient(&redis.Options{Addr: server.Addr()})
	common.RedisEnabled = true
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() {
		_ = common.RDB.Close()
		common.RDB = previousClient
		common.RedisEnabled = previousRedisEnabled
		common.AutomaticDisableChannelEnabled = previousAutoDisableEnabled
	})
	require.NoError(t, common.RedisSet(channelAutoDisableBlockedKey(highPriority.Id), `{}`, time.Minute))

	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	param := &RetryParam{
		Ctx:         ctx,
		TokenGroup:  "vip",
		ModelName:   "MODEL_X",
		RequestPath: "/v1/responses",
		Retry:       common.GetPointer(0),
	}

	selected, _, _, err := CacheGetRandomSatisfiedChannelWithRoute(param)

	require.NoError(t, err)
	require.NotNil(t, selected)
	assert.Equal(t, available.Id, selected.Id)
	_, excluded := param.ExcludedChannelIDs[highPriority.Id]
	assert.True(t, excluded)
}

func TestCacheGetRandomSatisfiedChannelWithRouteReturnsNoneWhenAllChannelsAreTemporaryDisabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupChannelSelectProtocolTestDB(t)
	first := createProtocolSelectionChannel(t, db, "first", 10, constant.EndpointTypeOpenAIResponse)
	second := createProtocolSelectionChannel(t, db, "second", 1, constant.EndpointTypeOpenAIResponse)

	server, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(server.Close)
	previousClient := common.RDB
	previousRedisEnabled := common.RedisEnabled
	previousAutoDisableEnabled := common.AutomaticDisableChannelEnabled
	common.RDB = redis.NewClient(&redis.Options{Addr: server.Addr()})
	common.RedisEnabled = true
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() {
		_ = common.RDB.Close()
		common.RDB = previousClient
		common.RedisEnabled = previousRedisEnabled
		common.AutomaticDisableChannelEnabled = previousAutoDisableEnabled
	})
	require.NoError(t, common.RedisSet(channelAutoDisableBlockedKey(first.Id), `{}`, time.Minute))
	require.NoError(t, common.RedisSet(channelAutoDisableBlockedKey(second.Id), `{}`, time.Minute))

	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	selected, plan, _, err := CacheGetRandomSatisfiedChannelWithRoute(&RetryParam{
		Ctx:         ctx,
		TokenGroup:  "vip",
		ModelName:   "MODEL_X",
		RequestPath: "/v1/responses",
		Retry:       common.GetPointer(0),
	})

	require.NoError(t, err)
	assert.Nil(t, selected)
	assert.Nil(t, plan)
}

func TestSelectChannelForRequestSkipsTemporarilyDisabledChannel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := setupChannelSelectProtocolTestDB(t)
	blocked := createProtocolSelectionChannel(t, db, "blocked", 10, constant.EndpointTypeOpenAIResponse)
	available := createProtocolSelectionChannel(t, db, "available", 1, constant.EndpointTypeOpenAIResponse)

	server, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(server.Close)
	previousClient := common.RDB
	previousRedisEnabled := common.RedisEnabled
	previousAutoDisableEnabled := common.AutomaticDisableChannelEnabled
	common.RDB = redis.NewClient(&redis.Options{Addr: server.Addr()})
	common.RedisEnabled = true
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() {
		_ = common.RDB.Close()
		common.RDB = previousClient
		common.RedisEnabled = previousRedisEnabled
		common.AutomaticDisableChannelEnabled = previousAutoDisableEnabled
	})
	require.NoError(t, common.RedisSet(channelAutoDisableBlockedKey(blocked.Id), `{}`, time.Minute))

	for _, memoryCacheEnabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("memory_cache_%t", memoryCacheEnabled), func(t *testing.T) {
			common.MemoryCacheEnabled = memoryCacheEnabled
			if memoryCacheEnabled {
				model.InitChannelCache()
			}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			selected, _, selectErr := SelectChannelForRequest(ctx, "MODEL_X", &RetryParam{
				Ctx:         ctx,
				TokenGroup:  "vip",
				ModelName:   "MODEL_X",
				RequestPath: "/v1/responses",
				Retry:       common.GetPointer(0),
			})
			require.Nil(t, selectErr)
			require.NotNil(t, selected)
			assert.Equal(t, available.Id, selected.Id)
		})
	}
}
