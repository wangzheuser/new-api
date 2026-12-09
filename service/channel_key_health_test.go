package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// setupMultiKeyHealthRedis installs an isolated Redis instance and restores globals after the test.
func setupMultiKeyHealthRedis(t *testing.T) *miniredis.Miniredis {
	t.Helper()
	server, err := miniredis.Run()
	require.NoError(t, err)
	previousClient := common.RDB
	previousRedisEnabled := common.RedisEnabled
	previousAutoDisableEnabled := common.AutomaticDisableChannelEnabled
	common.RDB = redis.NewClient(&redis.Options{Addr: server.Addr()})
	common.RedisEnabled = true
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() {
		_ = common.RDB.Close()
		server.Close()
		common.RDB = previousClient
		common.RedisEnabled = previousRedisEnabled
		common.AutomaticDisableChannelEnabled = previousAutoDisableEnabled
	})
	return server
}

type channelKeyConcurrencyAfterProcessHook struct {
	afterProcess func(context.Context, redis.Cmder) error
}

func (channelKeyConcurrencyAfterProcessHook) BeforeProcess(ctx context.Context, _ redis.Cmder) (context.Context, error) {
	return ctx, nil
}

func (hook channelKeyConcurrencyAfterProcessHook) AfterProcess(ctx context.Context, cmd redis.Cmder) error {
	if hook.afterProcess != nil {
		return hook.afterProcess(ctx, cmd)
	}
	return nil
}

func (channelKeyConcurrencyAfterProcessHook) BeforeProcessPipeline(ctx context.Context, _ []redis.Cmder) (context.Context, error) {
	return ctx, nil
}

func (channelKeyConcurrencyAfterProcessHook) AfterProcessPipeline(context.Context, []redis.Cmder) error {
	return nil
}

// createMultiKeyHealthChannel persists a deterministic two-key channel.
func createMultiKeyHealthChannel(t *testing.T, db *gorm.DB, mode constant.MultiKeyMode) *model.Channel {
	t.Helper()
	autoBan := 1
	channel := &model.Channel{
		Type:        constant.ChannelTypeOpenAI,
		Key:         "KEY_A\nKEY_B",
		Status:      common.ChannelStatusEnabled,
		Name:        "multi-key-health",
		Models:      "MODEL_X",
		Group:       "default",
		AutoBan:     &autoBan,
		CreatedTime: common.GetTimestamp(),
		ChannelInfo: model.ChannelInfo{
			IsMultiKey:         true,
			MultiKeySize:       2,
			MultiKeyMode:       mode,
			MultiKeyStatusList: make(map[int]int),
		},
	}
	require.NoError(t, db.Create(channel).Error)
	return channel
}

// upstreamStatusError builds an error carrying the unmodified upstream status code.
func upstreamStatusError(statusCode int, message string) *types.NewAPIError {
	return types.NewOpenAIError(
		errors.New(message),
		types.ErrorCodeBadResponseStatusCode,
		statusCode,
		types.ErrOptionWithUpstreamStatusCode(statusCode),
	)
}

func TestClassifyMultiKeyFailureUsesOnlyRealUpstreamStatus(t *testing.T) {
	autoBan := 1
	channel := &model.Channel{
		AutoBan:     &autoBan,
		ChannelInfo: model.ChannelInfo{IsMultiKey: true},
	}
	previous := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticDisableChannelEnabled = previous })

	action, statusCode := ClassifyMultiKeyFailure(channel, upstreamStatusError(http.StatusTooManyRequests, "limited"))
	assert.Equal(t, MultiKeyFailureTemporary, action)
	assert.Equal(t, http.StatusTooManyRequests, statusCode)

	action, statusCode = ClassifyMultiKeyFailure(channel, upstreamStatusError(http.StatusUnauthorized, "invalid key"))
	assert.Equal(t, MultiKeyFailurePersistent, action)
	assert.Equal(t, http.StatusUnauthorized, statusCode)

	local429 := types.NewOpenAIError(errors.New("local limit"), types.ErrorCodeBadResponseStatusCode, http.StatusTooManyRequests)
	action, _ = ClassifyMultiKeyFailure(channel, local429)
	assert.Equal(t, MultiKeyFailureNone, action)

	mapped429 := types.NewOpenAIError(
		errors.New("mapped"),
		types.ErrorCodeBadResponseStatusCode,
		http.StatusTooManyRequests,
		types.ErrOptionWithUpstreamStatusCode(http.StatusInternalServerError),
	)
	action, _ = ClassifyMultiKeyFailure(channel, mapped429)
	assert.Equal(t, MultiKeyFailureTemporary, action)
}

// TestClassifyProviderSpecificCredentialFailures 区分临时权限、余额和永久凭据失效。
func TestClassifyProviderSpecificCredentialFailures(t *testing.T) {
	autoBan := 1
	channel := &model.Channel{AutoBan: &autoBan, ChannelInfo: model.ChannelInfo{IsMultiKey: true}}
	previous := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticDisableChannelEnabled = previous })

	cline := upstreamStatusError(http.StatusPaymentRequired, "Cline Credits balance is too low")
	action, _ := ClassifyMultiKeyFailure(channel, cline)
	assert.Equal(t, MultiKeyFailureTemporary, action)

	kimi := upstreamStatusError(http.StatusForbidden, "Kimi Code access denied")
	action, _ = ClassifyMultiKeyFailure(channel, kimi)
	assert.Equal(t, MultiKeyFailureTemporary, action)
}

func TestTemporaryMultiKeyDisableSkipsKeyAndExpires(t *testing.T) {
	server := setupMultiKeyHealthRedis(t)
	db := setupChannelSelectProtocolTestDB(t)
	channel := createMultiKeyHealthChannel(t, db, constant.MultiKeyModeRandom)

	action, handled := HandleMultiKeyFailure(channel, 0, "KEY_A", upstreamStatusError(http.StatusTooManyRequests, "quota exceeded for KEY_A"))
	assert.Equal(t, MultiKeyFailureTemporary, action)
	assert.True(t, handled)

	temporary := LoadMultiKeyTemporaryDisableInfo(channel)
	require.Contains(t, temporary, 0)
	assert.Equal(t, http.StatusTooManyRequests, temporary[0].StatusCode)
	assert.NotContains(t, temporary[0].Reason, "KEY_A")
	assert.Contains(t, server.Keys(), multiKeyTemporaryDisableKey(channel.Id, "KEY_A"))
	for _, redisKey := range server.Keys() {
		assert.NotContains(t, redisKey, "KEY_A")
	}

	selected, index, selectErr := SelectNextEnabledChannelKey(channel, nil)
	require.Nil(t, selectErr)
	assert.Equal(t, "KEY_B", selected)
	assert.Equal(t, 1, index)
	assert.True(t, ClearMultiKeyTemporaryDisable(channel.Id, "KEY_A"))
	assert.Empty(t, LoadMultiKeyTemporaryDisableInfo(channel))

	_, handled = HandleMultiKeyFailure(channel, 0, "KEY_A", upstreamStatusError(http.StatusTooManyRequests, "quota exceeded"))
	assert.True(t, handled)

	server.FastForward(25 * time.Hour)
	assert.Empty(t, LoadMultiKeyTemporaryDisableInfo(channel))
}

func TestMultiKeyRequestExclusionWorksForPolling(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	db := setupChannelSelectProtocolTestDB(t)
	channel := createMultiKeyHealthChannel(t, db, constant.MultiKeyModePolling)

	selected, index, selectErr := SelectNextEnabledChannelKey(channel, map[string]struct{}{
		MultiKeyFingerprint("KEY_A"): {},
	})

	require.Nil(t, selectErr)
	assert.Equal(t, "KEY_B", selected)
	assert.Equal(t, 1, index)
}

func TestAllCoolingKeysBlockPoolUntilEarliestExpiry(t *testing.T) {
	server := setupMultiKeyHealthRedis(t)
	db := setupChannelSelectProtocolTestDB(t)
	channel := createMultiKeyHealthChannel(t, db, constant.MultiKeyModeRandom)
	limited := upstreamStatusError(http.StatusTooManyRequests, "quota exceeded")

	_, handled := HandleMultiKeyFailure(channel, 0, "KEY_A", limited)
	assert.True(t, handled)
	assert.False(t, IsMultiKeyPoolTemporarilyDisabled(channel.Id))
	_, handled = HandleMultiKeyFailure(channel, 1, "KEY_B", limited)
	assert.True(t, handled)
	assert.True(t, IsMultiKeyPoolTemporarilyDisabled(channel.Id))
	assert.True(t, IsChannelTemporarilyDisabled(channel.Id))
	poolInfo := LoadChannelTemporaryAutoDisable(channel.Id)
	require.NotNil(t, poolInfo)
	assert.Equal(t, "all keys temporarily unavailable", poolInfo.Reason)
	assert.True(t, IsChannelRoutingBlocked(channel, "MODEL_A"))
	assert.True(t, ClearMultiKeyTemporaryDisable(channel.Id, "KEY_A"))
	assert.False(t, IsMultiKeyPoolTemporarilyDisabled(channel.Id))
	assert.False(t, IsChannelRoutingBlocked(channel, "MODEL_B"))

	server.FastForward(server.TTL(multiKeyTemporaryDisableKey(channel.Id, "KEY_B")) + time.Second)
	assert.False(t, IsMultiKeyPoolTemporarilyDisabled(channel.Id))
}

func TestChannelSelectionSkipsFullyCoolingMultiKeyPool(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	db := setupChannelSelectProtocolTestDB(t)
	highPriority := createProtocolSelectionChannel(t, db, "cooling-multi-key", 10, constant.EndpointTypeOpenAIResponse)
	available := createProtocolSelectionChannel(t, db, "available", 1, constant.EndpointTypeOpenAIResponse)
	highPriority.Key = "KEY_A\nKEY_B"
	highPriority.ChannelInfo = model.ChannelInfo{
		IsMultiKey:   true,
		MultiKeySize: 2,
		MultiKeyMode: constant.MultiKeyModeRandom,
	}
	require.NoError(t, db.Save(highPriority).Error)
	require.NoError(t, common.RedisSet(multiKeyPoolBlockedKey(highPriority.Id), "1", time.Minute))

	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	selected, _, _, err := CacheGetRandomSatisfiedChannelWithRoute(&RetryParam{
		Ctx:         ctx,
		TokenGroup:  "vip",
		ModelName:   "MODEL_X",
		RequestPath: "/v1/responses",
		Retry:       common.GetPointer(0),
	})

	require.NoError(t, err)
	require.NotNil(t, selected)
	assert.Equal(t, available.Id, selected.Id)
}

func TestPersistentMultiKeyDisableKeepsOtherKeyAvailable(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	db := setupChannelSelectProtocolTestDB(t)
	channel := createMultiKeyHealthChannel(t, db, constant.MultiKeyModeRandom)

	action, handled := HandleMultiKeyFailure(channel, 0, "KEY_A", upstreamStatusError(http.StatusUnauthorized, "invalid KEY_A"))
	assert.Equal(t, MultiKeyFailurePersistent, action)
	assert.True(t, handled)

	updated, err := model.GetChannelById(channel.Id, true)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusAutoDisabled, updated.ChannelInfo.MultiKeyStatusList[0])
	assert.Equal(t, common.ChannelStatusEnabled, updated.Status)
	assert.NotContains(t, updated.ChannelInfo.MultiKeyDisabledReason[0], "KEY_A")

	selected, index, selectErr := SelectNextEnabledChannelKey(updated, nil)
	require.Nil(t, selectErr)
	assert.Equal(t, "KEY_B", selected)
	assert.Equal(t, 1, index)
}

func TestTemporaryMultiKeyDisableFailsOpenWithoutRedis(t *testing.T) {
	autoBan := 1
	channel := &model.Channel{
		Id:      99,
		Key:     "KEY_A\nKEY_B",
		AutoBan: &autoBan,
		ChannelInfo: model.ChannelInfo{
			IsMultiKey:   true,
			MultiKeySize: 2,
			MultiKeyMode: constant.MultiKeyModeRandom,
		},
	}
	previousRedisEnabled := common.RedisEnabled
	previousAutoDisableEnabled := common.AutomaticDisableChannelEnabled
	common.RedisEnabled = false
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() {
		common.RedisEnabled = previousRedisEnabled
		common.AutomaticDisableChannelEnabled = previousAutoDisableEnabled
	})

	action, handled := HandleMultiKeyFailure(channel, 0, "KEY_A", upstreamStatusError(http.StatusTooManyRequests, "limited"))
	assert.Equal(t, MultiKeyFailureTemporary, action)
	assert.True(t, handled)
	assert.Empty(t, LoadMultiKeyTemporaryDisableInfo(channel))

	selected, _, selectErr := SelectNextEnabledChannelKey(channel, nil)
	require.Nil(t, selectErr)
	assert.Contains(t, []string{"KEY_A", "KEY_B"}, selected)
}

func TestEffectiveMultiKeyAutoDisableOverride(t *testing.T) {
	channel := &model.Channel{
		OtherSettings: `{"multi_key_auto_disable_override":{"temporary_status_codes":"408,429","persistent_status_codes":"401,403","temporary_disable_minutes":30}}`,
	}

	setting := effectiveMultiKeyAutoDisableConfig(channel)
	assert.Equal(t, "408,429", setting.TemporaryStatusCodes)
	assert.Equal(t, "401,403", setting.PersistentStatusCodes)
	assert.Equal(t, 30, setting.TemporaryDisableMinutes)
}

func TestAcquireChannelKeyConcurrencyCleansMemberWhenReplyFails(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	ctx := context.Background()
	const channelID = 509
	const key = "reply-failure-key"
	redisKey := "newapi:channel-key-concurrency:v1:{509}:" + MultiKeyFingerprint(key)
	replyErr := errors.New("simulated Redis reply failure")
	luaExecuted := make(chan struct{}, 1)
	common.RDB.AddHook(channelKeyConcurrencyAfterProcessHook{afterProcess: func(_ context.Context, cmd redis.Cmder) error {
		if (cmd.Name() == "eval" || cmd.Name() == "evalsha") && cmd.Err() == nil {
			luaExecuted <- struct{}{}
			return replyErr
		}
		return nil
	}})

	lease, acquired, err := AcquireChannelKeyConcurrency(ctx, channelID, key, 1)
	require.ErrorIs(t, err, replyErr)
	require.Nil(t, lease)
	assert.False(t, acquired)
	select {
	case <-luaExecuted:
	default:
		t.Fatal("Redis Lua command did not execute before its reply failed")
	}

	count, err := common.RDB.ZCard(ctx, redisKey).Result()
	require.NoError(t, err)
	assert.Zero(t, count)
}

func TestChannelKeyConcurrencyReleaseDuringRenewDoesNotMarkLost(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	lease, acquired, err := AcquireChannelKeyConcurrency(context.Background(), 510, "release-during-renew", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	t.Cleanup(lease.Release)

	renewEntered := make(chan struct{})
	var enteredOnce sync.Once
	common.RDB.AddHook(channelKeyConcurrencyAfterProcessHook{afterProcess: func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "eval" && cmd.Err() == nil {
			enteredOnce.Do(func() { close(renewEntered) })
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}})

	renewedResult := make(chan bool, 1)
	renewError := make(chan error, 1)
	go func() {
		renewed, err := lease.renew()
		renewedResult <- renewed
		renewError <- err
	}()
	select {
	case <-renewEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("renew Lua did not reach the synchronized in-flight point")
	}

	lease.Release()
	assert.False(t, <-renewedResult)
	require.ErrorIs(t, <-renewError, context.Canceled)
	assert.False(t, lease.Lost())
}

func TestAcquireChannelKeyConcurrencyEnforcesLimitAndRelease(t *testing.T) {
	setupMultiKeyHealthRedis(t)

	const attempts = 12
	start := make(chan struct{})
	leases := make(chan *ChannelKeyConcurrencyLease, attempts)
	errs := make(chan error, attempts)
	var workers sync.WaitGroup
	for range attempts {
		workers.Go(func() {
			<-start
			lease, acquired, err := AcquireChannelKeyConcurrency(context.Background(), 501, "shared-key", 1)
			if err != nil {
				errs <- err
				return
			}
			if acquired {
				leases <- lease
			}
		})
	}
	close(start)
	workers.Wait()
	close(leases)
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	var active []*ChannelKeyConcurrencyLease
	for lease := range leases {
		active = append(active, lease)
	}
	require.Len(t, active, 1)
	active[0].Release()
	active[0].Release()

	reacquired, acquired, err := AcquireChannelKeyConcurrency(context.Background(), 501, "shared-key", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	require.NotNil(t, reacquired)
	reacquired.Release()
}

func TestAcquireChannelKeyConcurrencyCleansExpiredMembers(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	ctx := context.Background()

	expired, acquired, err := AcquireChannelKeyConcurrency(ctx, 502, "key", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	require.NoError(t, common.RDB.ZAdd(ctx, expired.key, &redis.Z{
		Score:  float64(time.Now().Add(-time.Second).UnixMilli()),
		Member: expired.member,
	}).Err())

	current, acquired, err := AcquireChannelKeyConcurrency(ctx, 502, "key", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	require.NotNil(t, current)
	t.Cleanup(expired.Release)
	t.Cleanup(current.Release)

	count, err := common.RDB.ZCard(ctx, current.key).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(1), count)
}

func TestAcquireChannelKeyConcurrencyNoopAndRedisNil(t *testing.T) {
	previousClient := common.RDB
	common.RDB = nil
	t.Cleanup(func() { common.RDB = previousClient })

	for _, limit := range []int{0, -1} {
		lease, acquired, err := AcquireChannelKeyConcurrency(context.Background(), 503, "key", limit)
		require.NoError(t, err)
		require.True(t, acquired)
		require.NotNil(t, lease)
		require.NotNil(t, lease.Context())
		lease.Release()
	}

	lease, acquired, err := AcquireChannelKeyConcurrency(context.Background(), 503, "key", 1)
	assert.Nil(t, lease)
	assert.False(t, acquired)
	require.ErrorContains(t, err, "Redis client is not initialized")
}

func TestAcquireChannelKeyConcurrencySeparatesFingerprintedKeys(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	ctx := context.Background()

	first, acquired, err := AcquireChannelKeyConcurrency(ctx, 504, "key-a", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	second, acquired, err := AcquireChannelKeyConcurrency(ctx, 504, "key-b", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	third, acquired, err := AcquireChannelKeyConcurrency(ctx, 505, "key-a", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	require.NotNil(t, first)
	require.NotNil(t, second)
	require.NotNil(t, third)
	first.Release()
	second.Release()
	third.Release()
}

func TestAcquireChannelKeyConcurrencyCancelsContextWhenLeaseMemberIsLost(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	ctx := context.Background()

	lease, acquired, err := AcquireChannelKeyConcurrency(ctx, 505, "key", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	require.NoError(t, common.RDB.ZRem(ctx, lease.key, lease.member).Err())

	renewed, err := lease.renew()
	require.NoError(t, err)
	require.False(t, renewed)
	require.ErrorIs(t, lease.Context().Err(), context.Canceled)
	lease.Release()
}

func TestSelectChannelKeyWithConcurrencyFallsBackToAnotherKey(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	db := setupChannelSelectProtocolTestDB(t)
	channel := createMultiKeyHealthChannel(t, db, constant.MultiKeyModePolling)
	channel.ChannelInfo.KeyConcurrencyLimit = 1
	require.NoError(t, db.Model(channel).Update("channel_info", channel.ChannelInfo).Error)

	occupied, acquired, err := AcquireChannelKeyConcurrency(context.Background(), channel.Id, "KEY_A", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	t.Cleanup(occupied.Release)

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	key, index, apiErr := SelectChannelKeyWithConcurrencyForRequest(c, channel, "MODEL_X", nil, nil)
	require.Nil(t, apiErr)
	assert.Equal(t, "KEY_B", key)
	assert.Equal(t, 1, index)
	assert.False(t, ChannelKeyConcurrencyBusy(c))

	selected := TakeChannelKeyConcurrencyLease(c)
	require.NotNil(t, selected)
	t.Cleanup(selected.Release)
}

func TestSelectChannelKeyWithConcurrencyReturnsRetryableBusyWithoutDisabling(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	autoBan := 1
	channel := &model.Channel{Id: 506, Key: "single-key", AutoBan: &autoBan, ChannelInfo: model.ChannelInfo{KeyConcurrencyLimit: 1}}
	occupied, acquired, err := AcquireChannelKeyConcurrency(context.Background(), channel.Id, channel.Key, 1)
	require.NoError(t, err)
	require.True(t, acquired)
	t.Cleanup(occupied.Release)

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	_, _, apiErr := SelectChannelKeyWithConcurrencyForRequest(c, channel, "MODEL_X", nil, nil)
	require.NotNil(t, apiErr)
	assert.Equal(t, types.ErrorCode(ErrorCodeChannelKeyConcurrencyBusy), apiErr.GetErrorCode())
	assert.Equal(t, http.StatusServiceUnavailable, apiErr.StatusCode)
	assert.Equal(t, "1", c.Writer.Header().Get("Retry-After"))
	assert.True(t, ChannelKeyConcurrencyBusy(c))
	assert.False(t, ShouldDisableChannel(apiErr))
	assert.False(t, ShouldRetryRelayError(c, apiErr, 1))
}

func TestChannelKeyConcurrencyRequestContextFollowsSubmissionOwner(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	lease, acquired, err := AcquireChannelKeyConcurrency(context.Background(), 507, "key", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	t.Cleanup(lease.Release)

	clientContext, disconnectClient := context.WithCancel(context.Background())
	defer disconnectClient()
	submissionContext, cancelSubmission := context.WithCancel(context.WithoutCancel(clientContext))
	defer cancelSubmission()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/task", nil).WithContext(submissionContext)
	c.Set(channelKeyConcurrencyRequestLeaseKey, lease)
	upstreamContext := ChannelKeyConcurrencyRequestContext(c)

	transferredLease := TakeChannelKeyConcurrencyLease(c)
	require.Same(t, lease, transferredLease)
	ReleaseChannelKeyConcurrencyLease(c)
	assert.NoError(t, upstreamContext.Err())
	assert.False(t, ChannelKeyConcurrencyLeaseActive(c))

	blockedLease, acquired, err := AcquireChannelKeyConcurrency(context.Background(), 507, "key", 1)
	require.NoError(t, err)
	if acquired {
		require.NotNil(t, blockedLease)
		blockedLease.Release()
	}
	assert.False(t, acquired, "request cleanup after Take must leave the transferred slot held")

	disconnectClient()
	assert.NoError(t, upstreamContext.Err())
	cancelSubmission()
	require.Eventually(t, func() bool { return upstreamContext.Err() != nil }, time.Second, time.Millisecond)
}

func TestChannelKeyConcurrencyRequestContextCancelsWhenTransferredLeaseIsLost(t *testing.T) {
	setupMultiKeyHealthRedis(t)
	ctx := context.Background()
	lease, acquired, err := AcquireChannelKeyConcurrency(ctx, 508, "key", 1)
	require.NoError(t, err)
	require.True(t, acquired)
	t.Cleanup(lease.Release)

	submissionContext, cancelSubmission := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelSubmission()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(submissionContext)
	c.Set(channelKeyConcurrencyRequestLeaseKey, lease)
	upstreamContext := ChannelKeyConcurrencyRequestContext(c)
	transferredLease := TakeChannelKeyConcurrencyLease(c)
	require.Same(t, lease, transferredLease)
	ReleaseChannelKeyConcurrencyLease(c)
	assert.NoError(t, upstreamContext.Err())

	require.NoError(t, common.RDB.ZRem(ctx, lease.key, lease.member).Err())
	_, err = transferredLease.renew()
	require.NoError(t, err)
	require.True(t, transferredLease.Lost())
	require.Eventually(t, func() bool { return upstreamContext.Err() != nil }, time.Second, time.Millisecond)
}
