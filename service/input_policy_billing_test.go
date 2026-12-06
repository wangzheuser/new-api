package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// inputPolicyBillingInfo provides explicit prices and deterministic independent cache draws.
func inputPolicyBillingInfo() *relaycommon.RelayInfo {
	return &relaycommon.RelayInfo{
		RelayFormat: types.RelayFormatOpenAI, OriginModelName: "m", StartTime: time.Now(),
		ChannelMeta:          &relaycommon.ChannelMeta{ChannelId: 1, UpstreamModelName: "m"},
		PriceData:            types.PriceData{ModelRatio: 1, CompletionRatio: 2, CacheRatio: 0.1, CacheCreationRatio: 1.25, CacheCreation5mRatio: 1.25, CacheCreation1hRatio: 2, GroupRatioInfo: types.GroupRatioInfo{GroupRatio: 1}},
		ContextTruncation:    &relaycommon.ContextTruncationState{Applied: true, Before: 1000, After: 100},
		CacheUsageSimulation: &relaycommon.CacheUsageState{Policy: dto.CacheUsageSimulationPolicy{}, Presence: "absent", HasInput: true, Samples: [2]int{}},
	}
}

func resetCachePrefixTest(t *testing.T) {
	t.Helper()
	oldRedis, oldClient, oldNow := common.RedisEnabled, common.RDB, cacheUsagePrefixNow
	common.RedisEnabled = false
	require.NoError(t, cacheUsagePrefixMemory.Purge())
	t.Cleanup(func() {
		require.NoError(t, cacheUsagePrefixMemory.Purge())
		common.RedisEnabled, common.RDB, cacheUsagePrefixNow = oldRedis, oldClient, oldNow
	})
}

func prepareCachePrefixTest(t *testing.T, ctx *gin.Context, info *relaycommon.RelayInfo, body string) {
	t.Helper()
	if ctx.Request.Header.Get("Session-Id") == "" {
		ctx.Request.Header.Set("Session-Id", t.Name())
	}
	PrepareCacheUsageSimulation(ctx, info, []byte(body), nil)
	require.Empty(t, info.CacheUsageSimulation.Reason)
	require.NotNil(t, info.CacheUsageSimulation.Context)
}

func cleanupCachePrefixTest(t *testing.T, key string) {
	t.Helper()
	client, useRedis := common.RDB, common.RedisEnabled
	t.Cleanup(func() {
		if useRedis && client != nil {
			require.NoError(t, client.Del(context.Background(), key).Err())
		} else {
			_, err := cacheUsagePrefixMemory.DeleteMany([]string{key})
			require.NoError(t, err)
		}
	})
}

func seedCachePrefixTest(t *testing.T, ctx *gin.Context, info *relaycommon.RelayInfo, body string, total, percent int) {
	t.Helper()
	seed := *info
	seed.ContextTruncation = nil
	seed.CacheUsageSimulation = &relaycommon.CacheUsageState{
		Policy: dto.CacheUsageSimulationPolicy{CreationTriggerPercent: common.GetPointer(100), ReadTriggerPercent: common.GetPointer(0),
			CreationTokenPercent: common.GetPointer(percent), ReadTokenPercent: common.GetPointer(100 - percent)},
		Presence: "absent", HasInput: true,
	}
	prepareCachePrefixTest(t, ctx, &seed, body)
	result := applyCacheUsageSimulation(ctx, &seed, &dto.Usage{PromptTokens: total})
	require.Positive(t, result.PromptTokensDetails.CachedCreationTokens)
	commitCacheUsagePrefix(ctx, &seed)
	require.Equal(t, "stored", seed.CacheUsageSimulation.Update)
}

// TestInputPolicyBillingSemanticMatrix verifies normalized billing and immutable raw upstream usage.
func TestInputPolicyBillingSemanticMatrix(t *testing.T) {
	resetCachePrefixTest(t)
	for _, semantic := range []string{"openai", "anthropic", "gemini"} {
		t.Run(semantic, func(t *testing.T) {
			ctx := newEntitlementBillingContext()
			info := inputPolicyBillingInfo()
			body := `{"model":"m","messages":[{"role":"user","content":"` + strings.Repeat("context ", 100) + `"}]}`
			seedCachePrefixTest(t, ctx, info, body, 100, 50)
			prepareCachePrefixTest(t, ctx, info, body)
			original := &dto.Usage{PromptTokens: 100, CompletionTokens: 10, UsageSemantic: semantic}
			billing := applyContextTruncationBilling(ctx, info, original)
			billing = applyCacheUsageSimulation(ctx, info, billing)
			assert.Equal(t, 100, original.PromptTokens)
			assert.Zero(t, original.PromptTokensDetails.CachedTokens)
			assert.Equal(t, 30, billing.PromptTokensDetails.CachedCreationTokens)
			assert.Equal(t, 50, billing.PromptTokensDetails.CachedTokens)
			summary := calculateTextQuotaSummary(ctx, info, billing)
			// Only the 100 sent tokens can be cached; the removed 900 stay ordinary input.
			assert.Equal(t, 983, summary.Quota)
			params := BuildTieredTokenParams(billing, semantic == "anthropic", billingexpr.UsedVars("p+c+cr+cc+len"))
			assert.EqualValues(t, 1000, params.Len)
		})
	}
}

// TestInputPolicyRealCacheAndPartialResponse ensures true cache and failed-stream semantics win.
func TestInputPolicyRealCacheAndPartialResponse(t *testing.T) {
	ctx := newEntitlementBillingContext()
	for _, state := range []string{"present", "invalid", "unknown"} {
		info := inputPolicyBillingInfo()
		info.CacheUsageSimulation.Presence = state
		info.CacheUsageSimulation.HasCache = state == "present"
		usage := &dto.Usage{PromptTokens: 100, CompletionTokens: 10, UsageSemantic: "openai"}
		got := applyCacheUsageSimulation(ctx, info, usage)
		assert.Same(t, usage, got)
		assert.False(t, info.CacheUsageSimulation.Applied)
	}
	info := inputPolicyBillingInfo()
	usage := &dto.Usage{PromptTokens: 100, CompletionTokens: 10, UsageSemantic: "anthropic", PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 1100, CachedCreationTokens: 200}}
	got := applyContextTruncationBilling(ctx, info, usage)
	assert.Zero(t, got.PromptTokens)
	assert.Equal(t, 1300, info.ContextTruncation.Billed)
	assert.Equal(t, "estimate_conflict", info.ContextTruncation.Reason)
	got = applyCacheUsageSimulation(ctx, info, got)
	assert.Equal(t, 1100, got.PromptTokensDetails.CachedTokens)
	assert.False(t, info.CacheUsageSimulation.Applied)
	info = inputPolicyBillingInfo()
	info.StreamStatus = relaycommon.NewStreamStatus()
	info.StreamStatus.SetBillingFinalization(relaycommon.BillingSettledPartial)
	got = applyCacheUsageSimulation(ctx, info, &dto.Usage{PromptTokens: 1000})
	assert.Zero(t, got.PromptTokensDetails.CachedTokens)
	assert.Equal(t, "partial_response", info.CacheUsageSimulation.Reason)
	for _, status := range []string{"failed", "cancelled", "incomplete", "timeout", "missing terminal"} {
		info := inputPolicyBillingInfo()
		info.IsStream = true
		info.StreamStatus = relaycommon.NewStreamStatus()
		switch status {
		case "failed":
			info.StreamStatus.MarkFailed("", "", 502)
		case "cancelled":
			info.StreamStatus.MarkCancelled()
		case "incomplete":
			info.StreamStatus.MarkIncomplete("interrupted")
		case "timeout":
			info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonTimeout, context.DeadlineExceeded)
		case "missing terminal":
			info.StreamStatus.RequireTerminal()
			info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonEOF, nil)
		}
		usage := &dto.Usage{PromptTokens: 1000}
		assert.Same(t, usage, applyCacheUsageSimulation(ctx, info, usage))
		assert.Equal(t, "partial_response", info.CacheUsageSimulation.Reason)
	}
}

func TestInputPolicyColdRequestCannotReadBeforeCreation(t *testing.T) {
	resetCachePrefixTest(t)
	info := inputPolicyBillingInfo()
	info.ContextTruncation = nil
	info.CacheUsageSimulation.Samples = [2]int{99, 0}
	ctx := newEntitlementBillingContext()
	prepareCachePrefixTest(t, ctx, info, `{"model":"m","messages":[{"role":"user","content":"first request"}]}`)
	usage := &dto.Usage{PromptTokens: 1000, CompletionTokens: 10}
	billed := applyCacheUsageSimulation(ctx, info, usage)
	assert.Zero(t, billed.PromptTokensDetails.CachedTokens)
	assert.Zero(t, billed.PromptTokensDetails.CachedCreationTokens)
	assert.Equal(t, 1000, billed.PromptTokens)
	assert.Equal(t, "cold_cache", info.CacheUsageSimulation.Reason)
	_, found, err := getCacheUsagePrefix(info.CacheUsageSimulation.Context.Key)
	require.NoError(t, err)
	assert.False(t, found)
}

func TestInputPolicyCachePrefixLifecycle(t *testing.T) {
	resetCachePrefixTest(t)
	now := time.Now()
	cacheUsagePrefixNow = func() time.Time { return now }
	ctx := newEntitlementBillingContext()
	body := `{"model":"m","input":"` + strings.Repeat("a", 10_000) + `"}`
	policy := dto.CacheUsageSimulationPolicy{
		CreationTriggerPercent: common.GetPointer(20), ReadTriggerPercent: common.GetPointer(80),
		CreationTokenPercent: common.GetPointer(10), ReadTokenPercent: common.GetPointer(90),
	}
	request := func(samples [2]int) *relaycommon.RelayInfo {
		info := inputPolicyBillingInfo()
		info.ContextTruncation = nil
		info.CacheUsageSimulation.Policy, info.CacheUsageSimulation.Samples = policy, samples
		prepareCachePrefixTest(t, ctx, info, body)
		return info
	}
	usage := &dto.Usage{PromptTokens: 10_000, CompletionTokens: 10}
	creating := request([2]int{0, 0})
	alreadySent := request([2]int{99, 0})
	created := applyCacheUsageSimulation(ctx, creating, usage)
	assert.Equal(t, 1000, created.PromptTokensDetails.CachedCreationTokens)
	assert.Zero(t, created.PromptTokensDetails.CachedTokens)
	commitCacheUsagePrefix(ctx, creating)
	require.Equal(t, "stored", creating.CacheUsageSimulation.Update)

	// A request sent before creation settled cannot observe that later write.
	assert.Same(t, usage, applyCacheUsageSimulation(ctx, alreadySent, usage))
	assert.Equal(t, "cold_cache", alreadySent.CacheUsageSimulation.Reason)
	reading := request([2]int{99, 0})
	read := applyCacheUsageSimulation(ctx, reading, usage)
	assert.Equal(t, 1000, read.PromptTokensDetails.CachedTokens)
	assert.Zero(t, read.PromptTokensDetails.CachedCreationTokens)
	now = now.Add(4 * time.Minute)
	commitCacheUsagePrefix(ctx, reading)
	assert.Equal(t, "stored", reading.CacheUsageSimulation.Update)
	now = now.Add(4 * time.Minute)
	both := request([2]int{0, 0})
	billed := applyCacheUsageSimulation(ctx, both, usage)
	assert.Equal(t, 1000, billed.PromptTokensDetails.CachedTokens)
	assert.Equal(t, 1000, billed.PromptTokensDetails.CachedCreationTokens)
	commitCacheUsagePrefix(ctx, both)
	warm := request([2]int{99, 0})
	assert.Equal(t, 2000, applyCacheUsageSimulation(ctx, warm, usage).PromptTokensDetails.CachedTokens)
	commitCacheUsagePrefix(ctx, warm)
	raw, found, err := getCacheUsagePrefix(warm.CacheUsageSimulation.Context.Key)
	require.NoError(t, err)
	require.True(t, found)
	commitCacheUsagePrefix(ctx, warm)
	afterDuplicate, _, err := getCacheUsagePrefix(warm.CacheUsageSimulation.Context.Key)
	require.NoError(t, err)
	assert.Equal(t, raw, afterDuplicate, "duplicate completion must not refresh state again")
	assert.NotContains(t, raw, strings.Repeat("a", 100), "cache storage contains digests, not prompt text")
	logState, err := common.Marshal(warm.CacheUsageSimulation)
	require.NoError(t, err)
	assert.NotContains(t, string(logState), warm.CacheUsageSimulation.Context.Key)
	assert.NotContains(t, string(logState), strings.Repeat("a", 100))

	// A long-running read may use its send-time snapshot, but cannot resurrect expired state.
	longRead := request([2]int{99, 0})
	now = now.Add(5 * time.Minute)
	assert.Equal(t, 2000, applyCacheUsageSimulation(ctx, longRead, usage).PromptTokensDetails.CachedTokens)
	commitCacheUsagePrefix(ctx, longRead)
	assert.Equal(t, "expired", longRead.CacheUsageSimulation.Update)
	expired := request([2]int{99, 0})
	assert.Equal(t, "expired", expired.CacheUsageSimulation.State)
	assert.Same(t, usage, applyCacheUsageSimulation(ctx, expired, usage))
	assert.Equal(t, "cold_cache", expired.CacheUsageSimulation.Reason)
	recreated := request([2]int{0, 0})
	assert.Equal(t, 1000, applyCacheUsageSimulation(ctx, recreated, usage).PromptTokensDetails.CachedCreationTokens)
	commitCacheUsagePrefix(ctx, recreated)
	assert.Equal(t, 1000, applyCacheUsageSimulation(ctx, request([2]int{99, 0}), usage).PromptTokensDetails.CachedTokens)
}

func TestInputPolicyCachePrefixCannotReadOnlyMatchingJSONEnvelope(t *testing.T) {
	resetCachePrefixTest(t)
	ctx := newEntitlementBillingContext()
	first := inputPolicyBillingInfo()
	first.ContextTruncation = nil
	prepareCachePrefixTest(t, ctx, first, `{"model":"m","input":"hello"}`)
	usage := &dto.Usage{PromptTokens: 10}
	assert.Equal(t, 3, applyCacheUsageSimulation(ctx, first, usage).PromptTokensDetails.CachedCreationTokens)
	commitCacheUsagePrefix(ctx, first)
	different := inputPolicyBillingInfo()
	different.ContextTruncation = nil
	different.CacheUsageSimulation.Samples = [2]int{99, 0}
	prepareCachePrefixTest(t, ctx, different, `{"model":"m","input":"world"}`)
	assert.Zero(t, applyCacheUsageSimulation(ctx, different, usage).PromptTokensDetails.CachedTokens)
}

func TestInputPolicyCachePrefixPreservesLargeToolNumbers(t *testing.T) {
	resetCachePrefixTest(t)
	ctx := newEntitlementBillingContext()
	body := `{"model":"m","messages":[{"role":"user","content":"lookup"},{"role":"assistant","content":[{"type":"tool_use","id":"call","name":"lookup","input":{"record_id":9007199254740993}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call","content":"ok"}]}]}`
	info := inputPolicyBillingInfo()
	info.ContextTruncation = nil
	info.RelayFormat = types.RelayFormatClaude
	seedCachePrefixTest(t, ctx, info, body, 1000, 100)
	info.CacheUsageSimulation.Policy = dto.CacheUsageSimulationPolicy{
		CreationTriggerPercent: common.GetPointer(0), ReadTriggerPercent: common.GetPointer(100),
		CreationTokenPercent: common.GetPointer(0), ReadTokenPercent: common.GetPointer(100),
	}
	changed := strings.Replace(body, "9007199254740993", "9007199254740992", 1)
	prepareCachePrefixTest(t, ctx, info, changed)
	billed := applyCacheUsageSimulation(ctx, info, &dto.Usage{PromptTokens: 1000, UsageSemantic: "anthropic"})
	assert.Less(t, billed.PromptTokensDetails.CachedTokens, 1000, "distinct tool arguments must not reuse the whole cached input")
}

func TestInputPolicyCachePrefixCapsDerivedUsageAtRawInput(t *testing.T) {
	resetCachePrefixTest(t)
	ctx := newEntitlementBillingContext()
	info := inputPolicyBillingInfo()
	info.ContextTruncation = nil
	prepareCachePrefixTest(t, ctx, info, `{"model":"m","input":"actual upstream input"}`)
	info.ObserveCacheUsage(types.RelayFormatOpenAI, []byte(`{"usage":{"prompt_tokens":100}}`))
	usage := &dto.Usage{PromptTokens: 1000}
	billed := applyCacheUsageSimulation(ctx, info, usage)
	assert.Equal(t, 30, billed.PromptTokensDetails.CachedCreationTokens)
	assert.Zero(t, billed.PromptTokensDetails.CachedTokens)
	assert.Equal(t, 1000, billed.PromptTokens, "existing billing total must stay unchanged")
}

func TestInputPolicyCachePrefixMatchingAndIsolation(t *testing.T) {
	resetCachePrefixTest(t)
	ctx := newEntitlementBillingContext()
	text := strings.Repeat("a", 5000)
	body := `{"model":"m","messages":[{"role":"user","content":"` + text + `"}]}`
	base := inputPolicyBillingInfo()
	base.ContextTruncation = nil
	seedCachePrefixTest(t, ctx, base, body, 1000, 50)
	usage := &dto.Usage{PromptTokens: 1000}
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"unchanged", body, 500},
		{"appended turn", strings.TrimSuffix(body, `]}`) + `,{"role":"assistant","content":"answer"},{"role":"user","content":"next"}]}`, 500},
		{"generation controls", strings.TrimSuffix(body, `}`) + `,"temperature":0,"max_tokens":32,"stream":true,"metadata":{"trace":"changed"}}`, 500},
		{"different first content", strings.Replace(body, text, strings.Repeat("b", 5000), 1), 0},
		{"different instructions", strings.TrimSuffix(body, `}`) + `,"instructions":"new system prompt"}`, 0},
		{"different tool schema", strings.TrimSuffix(body, `}`) + `,"tools":[{"type":"function","name":"new_tool"}]}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := inputPolicyBillingInfo()
			info.ContextTruncation = nil
			info.CacheUsageSimulation.Samples = [2]int{99, 0}
			prepareCachePrefixTest(t, ctx, info, tc.body)
			assert.Equal(t, tc.want, applyCacheUsageSimulation(ctx, info, usage).PromptTokensDetails.CachedTokens)
		})
	}
	prepareCachePrefixTest(t, ctx, base, body)
	points := base.CacheUsageSimulation.Context.Points
	require.Greater(t, len(points), 16)
	point := points[15]
	contentStart := strings.Index(string(base.CacheUsageSimulation.Context.Prefix), strings.Repeat("a", 100))
	change := point.Bytes + 1 - contentStart
	require.Greater(t, change, 0)
	modified := text[:change] + "b" + text[change+1:]
	partial := inputPolicyBillingInfo()
	partial.ContextTruncation = nil
	partial.CacheUsageSimulation.Samples = [2]int{99, 0}
	prepareCachePrefixTest(t, ctx, partial, strings.Replace(body, text, modified, 1))
	assert.Equal(t, point.Tokens, applyCacheUsageSimulation(ctx, partial, usage).PromptTokensDetails.CachedTokens)

	for _, tc := range []struct {
		name   string
		change func(*relaycommon.RelayInfo)
	}{
		{"user", func(info *relaycommon.RelayInfo) { info.UserId = 2 }},
		{"token", func(info *relaycommon.RelayInfo) { info.TokenId = 2 }},
		{"channel", func(info *relaycommon.RelayInfo) { info.ChannelId = 2 }},
		{"credential", func(info *relaycommon.RelayInfo) { info.ApiKey = "different-local-test-key" }},
		{"upstream address", func(info *relaycommon.RelayInfo) { info.ChannelBaseUrl = "http://other.invalid" }},
		{"model", func(info *relaycommon.RelayInfo) { info.UpstreamModelName = "other-model" }},
		{"protocol", func(info *relaycommon.RelayInfo) { info.RelayFormat = types.RelayFormatClaude }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := inputPolicyBillingInfo()
			info.ContextTruncation = nil
			info.CacheUsageSimulation.Samples = [2]int{99, 0}
			tc.change(info)
			prepareCachePrefixTest(t, ctx, info, body)
			assert.Zero(t, applyCacheUsageSimulation(ctx, info, usage).PromptTokensDetails.CachedTokens)
			assert.Equal(t, "cold_cache", info.CacheUsageSimulation.Reason)
		})
	}
	for _, tc := range []struct {
		name    string
		session string
		headers http.Header
	}{
		{"session", "new-session", nil},
		{"final credential override", ctx.Request.Header.Get("Session-Id"), http.Header{"Authorization": {"Bearer other-key"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := newEntitlementBillingContext()
			other.Request.Header.Set("Session-Id", tc.session)
			info := inputPolicyBillingInfo()
			info.ContextTruncation = nil
			info.CacheUsageSimulation.Samples = [2]int{99, 0}
			PrepareCacheUsageSimulation(other, info, []byte(body), tc.headers)
			assert.Zero(t, applyCacheUsageSimulation(other, info, usage).PromptTokensDetails.CachedTokens)
			assert.Equal(t, "cold_cache", info.CacheUsageSimulation.Reason)
		})
	}
	// Clients without a session identifier can still reuse identical input in their isolated scope.
	noSession := newEntitlementBillingContext()
	fallback := inputPolicyBillingInfo()
	fallback.ContextTruncation = nil
	fallback.CacheUsageSimulation.Samples = [2]int{0, 99}
	PrepareCacheUsageSimulation(noSession, fallback, []byte(body), nil)
	require.Equal(t, "content", fallback.CacheUsageSimulation.Identity)
	applyCacheUsageSimulation(noSession, fallback, usage)
	commitCacheUsagePrefix(noSession, fallback)
	other := inputPolicyBillingInfo()
	other.ContextTruncation = nil
	other.CacheUsageSimulation.Samples = [2]int{99, 0}
	PrepareCacheUsageSimulation(noSession, other, []byte(body), nil)
	assert.Equal(t, 300, applyCacheUsageSimulation(noSession, other, usage).PromptTokensDetails.CachedTokens)
}

func TestInputPolicyCachePrefixConcurrentCompletion(t *testing.T) {
	resetCachePrefixTest(t)
	ctx := newEntitlementBillingContext()
	body := `{"model":"m","input":"` + strings.Repeat("a", 10_000) + `"}`
	var requests []*relaycommon.RelayInfo
	for _, percent := range []int{10, 30} {
		info := inputPolicyBillingInfo()
		info.ContextTruncation = nil
		info.CacheUsageSimulation.Policy.CreationTokenPercent = common.GetPointer(percent)
		info.CacheUsageSimulation.Policy.ReadTokenPercent = common.GetPointer(50)
		prepareCachePrefixTest(t, ctx, info, body)
		applyCacheUsageSimulation(ctx, info, &dto.Usage{PromptTokens: 10_000})
		requests = append(requests, info)
	}
	var workers sync.WaitGroup
	for _, info := range requests {
		workers.Go(func() { commitCacheUsagePrefix(ctx, info) })
	}
	workers.Wait()
	read := inputPolicyBillingInfo()
	read.ContextTruncation = nil
	read.CacheUsageSimulation.Samples = [2]int{99, 0}
	prepareCachePrefixTest(t, ctx, read, body)
	assert.Equal(t, 3000, applyCacheUsageSimulation(ctx, read, &dto.Usage{PromptTokens: 10_000}).PromptTokensDetails.CachedTokens)

	// An older completion for different input must not overwrite a newer branch.
	resetCachePrefixTest(t)
	older, newer := inputPolicyBillingInfo(), inputPolicyBillingInfo()
	older.ContextTruncation, newer.ContextTruncation = nil, nil
	prepareCachePrefixTest(t, ctx, older, body)
	otherBody := strings.Replace(body, strings.Repeat("a", 10_000), strings.Repeat("b", 10_000), 1)
	prepareCachePrefixTest(t, ctx, newer, otherBody)
	applyCacheUsageSimulation(ctx, older, &dto.Usage{PromptTokens: 10_000})
	applyCacheUsageSimulation(ctx, newer, &dto.Usage{PromptTokens: 10_000})
	commitCacheUsagePrefix(ctx, newer)
	commitCacheUsagePrefix(ctx, older)
	assert.Equal(t, "state_changed", older.CacheUsageSimulation.Update)
	check := inputPolicyBillingInfo()
	check.ContextTruncation = nil
	check.CacheUsageSimulation.Samples = [2]int{99, 0}
	prepareCachePrefixTest(t, ctx, check, otherBody)
	assert.Equal(t, 3000, applyCacheUsageSimulation(ctx, check, &dto.Usage{PromptTokens: 10_000}).PromptTokensDetails.CachedTokens)
}

func TestInputPolicyCachePrefixStateValidation(t *testing.T) {
	resetCachePrefixTest(t)
	ctx := newEntitlementBillingContext()
	for _, tc := range []struct {
		body, reason string
	}{
		{`{"model":"m","input":""}`, "missing_cache_context"},
		{`{"model":"m","messages":[]}`, "missing_cache_context"},
		{`{"input":"hi","previous_response_id":null,"previous_response_id":"opaque"}`, "provider_state_reference"},
		{`{"input":"hi","input":[{"type":"message","content":[{"type":"input_image","image_url":"url"}]}]}`, "multimodal"},
		{`{"messages":[{"role":"user","content":"hi"}],"input":"different history"}`, "ambiguous_cache_context"},
		{strings.Repeat("x", (8<<20)+1), "cache_context_too_large"},
	} {
		info := inputPolicyBillingInfo()
		PrepareCacheUsageSimulation(ctx, info, []byte(tc.body), nil)
		assert.Equal(t, tc.reason, info.CacheUsageSimulation.Reason)
		usage := &dto.Usage{PromptTokens: 1000}
		assert.Same(t, usage, applyCacheUsageSimulation(ctx, info, usage))
	}
	body := `{"model":"m","input":"plain text"}`
	info := inputPolicyBillingInfo()
	info.ContextTruncation = nil
	prepareCachePrefixTest(t, ctx, info, body)
	key := info.CacheUsageSimulation.Context.Key
	for _, raw := range []string{
		`{`, `{}`, `{"points":[{"bytes":1,"tokens":-1,"hash":"` + strings.Repeat("0", 64) + `"}],"updated_at":1,"expires_at":1}`,
		`{"points":[{"bytes":1,"tokens":1,"hash":"` + strings.Repeat("z", 64) + `"}],"updated_at":1,"expires_at":1}`,
	} {
		require.NoError(t, cacheUsagePrefixMemory.SetWithTTL(key, raw, time.Minute))
		invalid := inputPolicyBillingInfo()
		invalid.ContextTruncation = nil
		PrepareCacheUsageSimulation(ctx, invalid, []byte(body), nil)
		assert.Equal(t, "invalid_cache_state", invalid.CacheUsageSimulation.Reason)
		usage := &dto.Usage{PromptTokens: 1000}
		assert.Same(t, usage, applyCacheUsageSimulation(ctx, invalid, usage))
	}
	common.RedisEnabled, common.RDB = true, nil
	unavailable := inputPolicyBillingInfo()
	PrepareCacheUsageSimulation(ctx, unavailable, []byte(body), nil)
	assert.Equal(t, "cache_state_unavailable", unavailable.CacheUsageSimulation.Reason)
}

func TestInputPolicyCachePrefixRealRedis(t *testing.T) {
	address := os.Getenv("TEST_CACHE_REDIS_ADDR")
	if address == "" {
		t.Skip("TEST_CACHE_REDIS_ADDR is not configured")
	}
	resetCachePrefixTest(t)
	client := redis.NewClient(&redis.Options{Addr: address})
	secondClient := redis.NewClient(&redis.Options{Addr: address})
	t.Cleanup(func() {
		require.NoError(t, secondClient.Close())
		require.NoError(t, client.Close())
	})
	require.NoError(t, client.Ping(context.Background()).Err())
	common.RedisEnabled, common.RDB = true, client
	ctx := newEntitlementBillingContext()
	body := `{"model":"m","input":"` + strings.Repeat("redis prefix ", 1000) + `"}`
	info := inputPolicyBillingInfo()
	info.ContextTruncation = nil
	prepareCachePrefixTest(t, ctx, info, body)
	billed := applyCacheUsageSimulation(ctx, info, &dto.Usage{PromptTokens: 1000})
	assert.Equal(t, 300, billed.PromptTokensDetails.CachedCreationTokens)
	assert.Zero(t, billed.PromptTokensDetails.CachedTokens)
	commitCacheUsagePrefix(ctx, info)
	require.Equal(t, "stored", info.CacheUsageSimulation.Update)
	key := info.CacheUsageSimulation.Context.Key
	t.Cleanup(func() { assert.NoError(t, client.Del(context.Background(), key).Err()) })
	common.RDB = secondClient
	warm := inputPolicyBillingInfo()
	warm.ContextTruncation = nil
	warm.CacheUsageSimulation.Samples = [2]int{99, 0}
	prepareCachePrefixTest(t, ctx, warm, body)
	assert.Equal(t, 300, applyCacheUsageSimulation(ctx, warm, &dto.Usage{PromptTokens: 1000}).PromptTokensDetails.CachedTokens)
	commitCacheUsagePrefix(ctx, warm)
	raw, err := client.Get(context.Background(), key).Result()
	require.NoError(t, err)
	assert.NotContains(t, raw, "redis prefix")
	ttl, err := client.PTTL(context.Background(), key).Result()
	require.NoError(t, err)
	assert.Positive(t, ttl)
	assert.LessOrEqual(t, ttl, 10*time.Minute)

	// Two independent Redis clients must retain the larger overlapping cached range.
	var requests []*relaycommon.RelayInfo
	for _, percent := range []int{10, 30} {
		next := inputPolicyBillingInfo()
		next.ContextTruncation = nil
		next.CacheUsageSimulation.Policy.CreationTokenPercent = common.GetPointer(percent)
		prepareCachePrefixTest(t, ctx, next, body)
		applyCacheUsageSimulation(ctx, next, &dto.Usage{PromptTokens: 1000})
		requests = append(requests, next)
	}
	var workers sync.WaitGroup
	for _, next := range requests {
		workers.Go(func() { commitCacheUsagePrefix(ctx, next) })
	}
	workers.Wait()
	common.RDB = client
	check := inputPolicyBillingInfo()
	check.ContextTruncation = nil
	check.CacheUsageSimulation.Policy.ReadTokenPercent = common.GetPointer(70)
	check.CacheUsageSimulation.Samples = [2]int{99, 0}
	prepareCachePrefixTest(t, ctx, check, body)
	assert.Equal(t, 600, applyCacheUsageSimulation(ctx, check, &dto.Usage{PromptTokens: 1000}).PromptTokensDetails.CachedTokens)

	require.NoError(t, client.Del(context.Background(), key).Err())
	update := inputPolicyBillingInfo()
	update.ContextTruncation = nil
	prepareCachePrefixTest(t, ctx, update, body)
	applyCacheUsageSimulation(ctx, update, &dto.Usage{PromptTokens: 1000})
	closed := redis.NewClient(&redis.Options{Addr: address})
	require.NoError(t, closed.Close())
	common.RDB = closed
	commitCacheUsagePrefix(ctx, update)
	assert.Equal(t, "unavailable", update.CacheUsageSimulation.Update)
	failedRead := inputPolicyBillingInfo()
	PrepareCacheUsageSimulation(ctx, failedRead, []byte(body), nil)
	assert.Equal(t, "cache_state_unavailable", failedRead.CacheUsageSimulation.Reason)
	common.RDB = client
	_, found, err := getCacheUsagePrefix(key)
	require.NoError(t, err)
	assert.False(t, found, "failed state writes must not create a readable cache")
}

// TestInputPolicyWalletSettlement exercises actual SQLite wallet, token, consume log and duplicate finalization.
func TestInputPolicyWalletSettlement(t *testing.T) {
	resetCachePrefixTest(t)
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	for _, partial := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "partial"}[partial], func(t *testing.T) {
			truncate(t)
			seedUser(t, 8101, 10000)
			seedToken(t, 8102, 8101, "input-policy-token", 10000)
			info := inputPolicyBillingInfo()
			info.UserId = 8101
			info.TokenId = 8102
			info.TokenKey = "input-policy-token"
			info.UsingGroup = "default"
			info.UserSetting = dto.UserSetting{BillingPreference: "wallet_only"}
			info.IsStream = true
			info.StreamStatus = relaycommon.NewStreamStatus()
			info.StreamStatus.MarkClientPayloadCommitted()
			ctx := newEntitlementBillingContext()
			prepareCachePrefixTest(t, ctx, info, `{"model":"m","messages":[{"role":"user","content":"sent context"}]}`)
			ctx.Set("token_name", "input-policy-token")
			session, apiErr := NewBillingSession(ctx, info, 100)
			require.Nil(t, apiErr)
			info.Billing = session
			require.NoError(t, session.Reserve(1200))
			usage := &dto.Usage{PromptTokens: 100, CompletionTokens: 10, UsageSemantic: "openai"}
			var relayErr *types.NewAPIError
			expected := 1028
			if partial {
				relayErr = types.NewOpenAIError(errors.New("stream interrupted"), types.ErrorCodeBadResponse, 502)
				expected = 1020
			}
			_, err := FinalizeTextBilling(ctx, info, usage, relayErr)
			require.NoError(t, err)
			_, err = FinalizeTextBilling(ctx, info, usage, relayErr)
			require.NoError(t, err)
			quota, err := model.GetUserQuota(8101, true)
			require.NoError(t, err)
			assert.Equal(t, 10000-expected, quota)
			var token model.Token
			require.NoError(t, model.DB.First(&token, 8102).Error)
			assert.Equal(t, 10000-expected, token.RemainQuota)
			var logs []model.Log
			require.NoError(t, model.LOG_DB.Where("user_id = ?", 8101).Find(&logs).Error)
			require.Len(t, logs, 1)
			assert.Equal(t, expected, logs[0].Quota)
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(logs[0].Other, &other))
			assert.Equal(t, true, other["context_truncated"])
			assert.Equal(t, !partial, info.CacheUsageSimulation.Applied)
			assert.Equal(t, 100, usage.PromptTokens)
			_, found, err := getCacheUsagePrefix(info.CacheUsageSimulation.Context.Key)
			require.NoError(t, err)
			assert.Equal(t, !partial, found)
		})
	}
}

// runCacheFallbackAccountingCases verifies raw observations, actual charges and one consume log per request.
func runCacheFallbackAccountingCases(t *testing.T, db, logDB *gorm.DB) {
	t.Helper()
	for _, tiered := range []bool{false, true} {
		for index, tc := range []struct {
			name             string
			format           types.RelayFormat
			frames           []string
			samples          [2]int
			read, write      int
			wantRead, wantCC int
			wantQuota        int
			reason           string
		}{
			{"chat missing", types.RelayFormatOpenAI, []string{`{"usage":{"prompt_tokens":1000}}`}, [2]int{0, 0}, 0, 0, 0, 300, 1095, ""},
			{"responses zero creation only", types.RelayFormatOpenAIResponses, []string{`{"response":{"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}}`}, [2]int{0, 99}, 0, 0, 0, 300, 1095, ""},
			{"claude zero read only", types.RelayFormatClaude, []string{`{"usage":{"input_tokens":1000,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}`}, [2]int{99, 0}, 0, 0, 0, 0, 1020, "cold_cache"},
			{"gemini zero neither draw", types.RelayFormatGemini, []string{`{"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":0}}`}, [2]int{99, 99}, 0, 0, 0, 0, 1020, "not_triggered"},
			{"real read", types.RelayFormatOpenAI, []string{`{"usage":{"prompt_tokens":1000,"prompt_tokens_details":{"cached_tokens":400}}}`}, [2]int{0, 0}, 400, 0, 400, 0, 660, "upstream_cache_present"},
			{"real one hour creation", types.RelayFormatClaude, []string{`{"usage":{"input_tokens":600,"cache_creation_input_tokens":400,"cache_creation":{"ephemeral_1h_input_tokens":400}}}`}, [2]int{0, 0}, 0, 400, 0, 400, 1420, "upstream_cache_present"},
			{"late real read", types.RelayFormatGemini, []string{
				`{"usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":0}}`,
				`{"usageMetadata":{"cachedContentTokenCount":400}}`,
				`{"usageMetadata":{"cachedContentTokenCount":0}}`,
			}, [2]int{0, 0}, 400, 0, 400, 0, 660, "upstream_cache_present"},
			{"raw cache lost in conversion", types.RelayFormatOpenAIResponses, []string{`{"response":{"usage":{"input_tokens":1000,"input_tokens_details":{"cache_write_tokens":400}}}}`}, [2]int{0, 0}, 0, 0, 0, 0, 1020, "upstream_cache_present"},
			{"raw cache lifetime detail only", types.RelayFormatOpenAIResponses, []string{`{"usage":{"input_tokens":1000,"input_tokens_details":{"cache_write_tokens_details":{"ttl_12h_tokens":400}}}}`}, [2]int{0, 0}, 0, 0, 0, 0, 1020, "upstream_cache_present"},
			{"derived cache", types.RelayFormatOpenAI, []string{`{"usage":{"prompt_tokens":1000}}`}, [2]int{0, 0}, 400, 0, 400, 0, 660, "existing_cache_usage"},
		} {
			t.Run(fmt.Sprintf("%s/tiered=%t", tc.name, tiered), func(t *testing.T) {
				user := model.User{Username: fmt.Sprintf("cache_fallback_%d_%t", index, tiered), Quota: 10000, Status: common.UserStatusEnabled}
				require.NoError(t, db.Create(&user).Error)
				token := model.Token{UserId: user.Id, Key: fmt.Sprintf("cache-fallback-%d-%t", index, tiered), Name: "cache-fallback", RemainQuota: 10000, Status: common.TokenStatusEnabled}
				require.NoError(t, db.Create(&token).Error)
				channel := model.Channel{Name: "cache-fallback", Key: "unused", Status: common.ChannelStatusEnabled}
				require.NoError(t, db.Create(&channel).Error)
				t.Cleanup(func() {
					require.NoError(t, logDB.Where("user_id = ?", user.Id).Delete(&model.Log{}).Error)
					require.NoError(t, db.Unscoped().Delete(&token).Error)
					require.NoError(t, db.Unscoped().Delete(&user).Error)
					require.NoError(t, db.Unscoped().Delete(&channel).Error)
				})
				info := inputPolicyBillingInfo()
				info.ContextTruncation = nil
				info.UserId, info.TokenId, info.TokenKey = user.Id, token.Id, token.Key
				info.ChannelId = channel.Id
				info.UsingGroup = "default"
				info.UserSetting = dto.UserSetting{BillingPreference: "wallet_only"}
				info.IsStream = true
				info.StreamStatus = relaycommon.NewStreamStatus()
				info.StreamStatus.MarkClientPayloadCommitted()
				info.CacheUsageSimulation = &relaycommon.CacheUsageState{Policy: dto.CacheUsageSimulationPolicy{}, Presence: "unknown", Samples: tc.samples}
				for _, frame := range tc.frames {
					info.ObserveCacheUsage(tc.format, []byte(frame))
				}
				usage := &dto.Usage{PromptTokens: 1000, CompletionTokens: 10, UsageSemantic: "openai", PromptTokensDetails: dto.InputTokenDetails{CachedTokens: tc.read, CachedCreationTokens: tc.write}}
				if tc.format == types.RelayFormatClaude {
					usage.UsageSemantic = "anthropic"
					usage.PromptTokens -= tc.read + tc.write
					usage.ClaudeCacheCreation1hTokens = tc.write
				}
				original := *usage
				if tiered {
					info.TieredBillingSnapshot = makeSnapshot(`tier("base", p * 2 + c * 4 + cc * 2.5 + cc1h * 4 + cr * 0.2)`, 1, 1000, 10)
				}
				ctx := newEntitlementBillingContext()
				prepareCachePrefixTest(t, ctx, info, `{"model":"m","messages":[{"role":"user","content":"cache accounting input"}]}`)
				cleanupCachePrefixTest(t, info.CacheUsageSimulation.Context.Key)
				reserve, err := EstimateCacheSimulationReserve(ctx, info, 1000, 10)
				require.NoError(t, err)
				reserve = max(reserve, tc.wantQuota)
				session, apiErr := NewBillingSession(ctx, info, reserve)
				require.Nil(t, apiErr)
				info.Billing = session
				_, err = FinalizeTextBilling(ctx, info, usage, nil)
				require.NoError(t, err)
				_, err = FinalizeTextBilling(ctx, info, usage, nil)
				require.NoError(t, err)
				require.NoError(t, db.First(&user, user.Id).Error)
				require.NoError(t, db.First(&token, token.Id).Error)
				assert.Equal(t, 10000-tc.wantQuota, user.Quota)
				assert.Equal(t, 10000-tc.wantQuota, token.RemainQuota)
				assert.Equal(t, tc.wantQuota, user.UsedQuota)
				assert.Equal(t, 1, user.RequestCount)
				var logs []model.Log
				require.NoError(t, logDB.Where("user_id = ?", user.Id).Find(&logs).Error)
				require.Len(t, logs, 1)
				assert.Equal(t, tc.wantQuota, logs[0].Quota)
				var other map[string]any
				require.NoError(t, common.UnmarshalJsonStr(logs[0].Other, &other))
				assert.EqualValues(t, tc.wantRead, other["cache_tokens"])
				if tc.wantCC > 0 || tc.reason == "" || tc.format == types.RelayFormatClaude {
					assert.EqualValues(t, tc.wantCC, other["cache_creation_tokens"])
				} else {
					assert.NotContains(t, other, "cache_creation_tokens")
				}
				assert.Equal(t, tc.reason, info.CacheUsageSimulation.Reason)
				if tc.reason == "" {
					assert.Equal(t, true, other["cache_usage_simulated"])
					assert.EqualValues(t, 1000, other["input_tokens_total"])
				} else {
					assert.NotContains(t, other, "cache_usage_simulated")
				}
				assert.Equal(t, original, *usage, "billing must not mutate raw upstream usage")
			})
		}
		t.Run(fmt.Sprintf("prefix lifecycle/tiered=%t", tiered), func(t *testing.T) {
			runCachePrefixAccountingCases(t, db, logDB, tiered)
		})
	}
}

func runCachePrefixAccountingCases(t *testing.T, db, logDB *gorm.DB, tiered bool) {
	t.Helper()
	lifecycleTest := t
	user := model.User{Username: fmt.Sprintf("cache_prefix_%t", tiered), Quota: 100_000, Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&user).Error)
	token := model.Token{UserId: user.Id, Key: fmt.Sprintf("cache-prefix-%t", tiered), Name: "cache-prefix", RemainQuota: 100_000, Status: common.TokenStatusEnabled}
	require.NoError(t, db.Create(&token).Error)
	channel := model.Channel{Name: "cache-prefix", Key: "unused", Status: common.ChannelStatusEnabled}
	require.NoError(t, db.Create(&channel).Error)
	t.Cleanup(func() {
		require.NoError(t, logDB.Where("user_id = ?", user.Id).Delete(&model.Log{}).Error)
		require.NoError(t, db.Unscoped().Delete(&token).Error)
		require.NoError(t, db.Unscoped().Delete(&user).Error)
		require.NoError(t, db.Unscoped().Delete(&channel).Error)
	})
	now, oldNow := time.Now(), cacheUsagePrefixNow
	cacheUsagePrefixNow = func() time.Time { return now }
	t.Cleanup(func() { cacheUsagePrefixNow = oldNow })
	ctx := newEntitlementBillingContext()
	ctx.Request.Header.Set("Session-Id", t.Name())
	text := strings.Repeat("a", 5000)
	body := `{"model":"m","input":"` + text + `"}`
	remaining, used, requestCount, logCount := 100_000, 0, 0, 0
	for index, tc := range []struct {
		name                          string
		samples                       [2]int
		wantCC, wantRead, quota       int
		partial, refund, settleFailed bool
		real, invalid, expired        bool
		reason                        string
	}{
		{name: "cold read cannot precede creation", samples: [2]int{99, 0}, quota: 1020, reason: "cold_cache"},
		{name: "first creation", samples: [2]int{0, 0}, wantCC: 100, quota: 1045},
		{name: "read bounded by creation", samples: [2]int{99, 0}, wantRead: 100, quota: 930},
		{name: "read and extend", samples: [2]int{0, 0}, wantCC: 100, wantRead: 100, quota: 955},
		{name: "partial cannot extend", samples: [2]int{0, 0}, partial: true, quota: 1020, reason: "partial_response"},
		{name: "refund cannot extend", samples: [2]int{0, 0}, refund: true},
		{name: "failed settlement cannot extend", samples: [2]int{0, 0}, settleFailed: true, wantCC: 100, wantRead: 200, quota: 865},
		{name: "invalid upstream usage preserved", samples: [2]int{0, 0}, invalid: true, quota: 1020, reason: "upstream_cache_invalid"},
		{name: "real cache wins", samples: [2]int{0, 0}, real: true, wantRead: 400, quota: 660, reason: "upstream_cache_present"},
		{name: "state unchanged by failed and real requests", samples: [2]int{99, 0}, wantRead: 200, quota: 840},
		{name: "neither draw leaves state alone", samples: [2]int{99, 99}, quota: 1020, reason: "not_triggered"},
		{name: "expired cannot read", samples: [2]int{99, 0}, expired: true, quota: 1020, reason: "cold_cache"},
		{name: "expired can create again", samples: [2]int{0, 0}, wantCC: 100, quota: 1045},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now = now.Add(time.Second)
			if tc.expired {
				now = now.Add(5 * time.Minute)
			}
			info := inputPolicyBillingInfo()
			info.ContextTruncation = nil
			info.UserId, info.TokenId, info.TokenKey, info.ChannelId = user.Id, token.Id, token.Key, channel.Id
			info.UsingGroup = "default"
			info.UserSetting = dto.UserSetting{BillingPreference: "wallet_only"}
			info.IsStream = true
			info.StreamStatus = relaycommon.NewStreamStatus()
			info.CacheUsageSimulation.Policy = dto.CacheUsageSimulationPolicy{
				CreationTriggerPercent: common.GetPointer(20), ReadTriggerPercent: common.GetPointer(80),
				CreationTokenPercent: common.GetPointer(10), ReadTokenPercent: common.GetPointer(90),
			}
			info.CacheUsageSimulation.Samples = tc.samples
			prepareCachePrefixTest(t, ctx, info, body)
			key := info.CacheUsageSimulation.Context.Key
			if index == 0 {
				cleanupCachePrefixTest(lifecycleTest, key)
			}
			before, _, err := getCacheUsagePrefix(key)
			require.NoError(t, err)
			if tiered {
				info.TieredBillingSnapshot = makeSnapshot(`tier("base", p * 2 + c * 4 + cc * 2.5 + cr * 0.2)`, 1, 1000, 10)
			}
			usage := &dto.Usage{PromptTokens: 1000, CompletionTokens: 10, UsageSemantic: "openai"}
			if tc.real {
				info.ObserveCacheUsage(types.RelayFormatOpenAI, []byte(`{"usage":{"prompt_tokens":1000,"prompt_tokens_details":{"cached_tokens":400}}}`))
				usage.PromptTokensDetails.CachedTokens = 400
			} else if tc.invalid {
				info.ObserveCacheUsage(types.RelayFormatOpenAI, []byte(`{"usage":{"prompt_tokens":1000,"prompt_tokens_details":{"cached_tokens":-1}}}`))
			}
			original := *usage
			reserve, err := EstimateCacheSimulationReserve(ctx, info, 1000, 10)
			require.NoError(t, err)
			reserve = max(reserve, tc.quota)
			if tc.settleFailed {
				reserve = 100
			}
			session, apiErr := NewBillingSession(ctx, info, reserve)
			require.Nil(t, apiErr)
			info.Billing = session
			if tc.settleFailed {
				require.NoError(t, db.Model(&token).Update("remain_quota", 1).Error)
			}
			var relayErr *types.NewAPIError
			if tc.partial || tc.refund {
				relayErr = types.NewOpenAIError(errors.New("local acceptance interrupted upstream"), types.ErrorCodeBadResponse, 502)
				if tc.partial {
					info.StreamStatus.MarkClientPayloadCommitted()
				}
			}
			final, err := FinalizeTextBilling(ctx, info, usage, relayErr)
			if tc.settleFailed {
				require.Error(t, err)
				assert.Equal(t, relaycommon.BillingFailed, final)
				remaining -= reserve
				require.NoError(t, db.First(&token, token.Id).Error)
				assert.Equal(t, 1, token.RemainQuota)
				require.NoError(t, db.Model(&token).Update("remain_quota", remaining).Error)
			} else {
				require.NoError(t, err)
				if !tc.refund {
					remaining -= tc.quota
					used += tc.quota
					requestCount++
				} else {
					assert.Equal(t, relaycommon.BillingRefunded, final)
					require.Eventually(t, func() bool {
						var value model.User
						return db.First(&value, user.Id).Error == nil && value.Quota == remaining
					}, time.Second, 5*time.Millisecond)
				}
			}
			_, duplicateErr := FinalizeTextBilling(ctx, info, usage, relayErr)
			if tc.settleFailed {
				require.Error(t, duplicateErr)
			} else {
				require.NoError(t, duplicateErr)
			}
			require.NoError(t, db.First(&user, user.Id).Error)
			require.NoError(t, db.First(&token, token.Id).Error)
			assert.Equal(t, remaining, user.Quota)
			assert.Equal(t, remaining, token.RemainQuota)
			assert.Equal(t, used, user.UsedQuota)
			assert.Equal(t, requestCount, user.RequestCount)
			if !tc.refund {
				logCount++
			}
			var logs []model.Log
			require.NoError(t, logDB.Where("user_id = ?", user.Id).Order("id").Find(&logs).Error)
			require.Len(t, logs, logCount)
			if !tc.refund {
				log := logs[len(logs)-1]
				assert.Equal(t, tc.quota, log.Quota)
				var other map[string]any
				require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
				assert.EqualValues(t, tc.wantRead, other["cache_tokens"])
				if tc.wantCC > 0 {
					assert.EqualValues(t, tc.wantCC, other["cache_creation_tokens"])
				}
				assert.Equal(t, tc.reason, info.CacheUsageSimulation.Reason)
			}
			after, _, err := getCacheUsagePrefix(key)
			require.NoError(t, err)
			if tc.partial || tc.refund || tc.settleFailed || tc.real || tc.invalid || tc.reason != "" {
				assert.Equal(t, before, after, "this outcome must not advance or refresh simulated cache state")
			} else {
				assert.Equal(t, "stored", info.CacheUsageSimulation.Update)
			}
			assert.Equal(t, original, *usage)
		})
	}
}

// TestInputPolicyReserveCoversCreationSurcharge checks the highest possible cache classification.
func TestInputPolicyReserveCoversCreationSurcharge(t *testing.T) {
	info := inputPolicyBillingInfo()
	quota, err := EstimateCacheSimulationReserve(newEntitlementBillingContext(), info, 1000, 10)
	require.NoError(t, err)
	assert.Equal(t, 1095, quota)
}

// TestInputPolicyTieredBilling keeps length tiers and opt-in cache variables consistent across semantics.
func TestInputPolicyTieredBilling(t *testing.T) {
	resetCachePrefixTest(t)
	for _, semantic := range []string{"openai", "anthropic"} {
		for _, tc := range []struct {
			expr  string
			quota int
		}{
			{`len >= 1000 ? tier("long", p * 2 + c * 4) : tier("short", p)`, 1020},
			{`len >= 1000 ? tier("long", p * 2 + c * 4 + cc * 2.5 + cr * 0.2) : tier("short", p)`, 983},
		} {
			ctx := newEntitlementBillingContext()
			ctx.Request.Header.Set("Session-Id", fmt.Sprintf("%s/%s/%d", t.Name(), semantic, tc.quota))
			info := inputPolicyBillingInfo()
			body := `{"model":"m","messages":[{"role":"user","content":"` + strings.Repeat("tier context ", 100) + `"}]}`
			seedCachePrefixTest(t, ctx, info, body, 100, 50)
			prepareCachePrefixTest(t, ctx, info, body)
			info.TieredBillingSnapshot = makeSnapshot(tc.expr, 1, 1000, 10)
			billing := applyContextTruncationBilling(ctx, info, &dto.Usage{PromptTokens: 100, CompletionTokens: 10, UsageSemantic: semantic})
			billing = applyCacheUsageSimulation(ctx, info, billing)
			params := BuildTieredTokenParams(billing, semantic == "anthropic", billingexpr.UsedVars(tc.expr))
			ok, quota, result := TryTieredSettle(info, params)
			require.True(t, ok)
			require.NotNil(t, result)
			expected := tc.quota
			// Existing Claude expression semantics keep P text-only even when cache variables are omitted.
			if semantic == "anthropic" && tc.quota == 1020 {
				expected = 940
			}
			assert.Equal(t, expected, quota)
			assert.Equal(t, "long", result.MatchedTier)
		}
	}
}

// TestInputPolicyNoTrimPreservesUpstreamBilling avoids replacing reported input when the rule did not run.
func TestInputPolicyNoTrimPreservesUpstreamBilling(t *testing.T) {
	info := inputPolicyBillingInfo()
	info.ContextTruncation.Applied = false
	info.CacheUsageSimulation = nil
	usage := &dto.Usage{PromptTokens: 5800}
	assert.Same(t, usage, applyContextTruncationBilling(newEntitlementBillingContext(), info, usage))
}

// TestInputPolicyRefundAndReserveFailure preserves wallet and token balances after a pre-payload failure.
func TestInputPolicyRefundAndReserveFailure(t *testing.T) {
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	truncate(t)
	seedUser(t, 8201, 1000)
	seedToken(t, 8202, 8201, "policy-refund-token", 500)
	info := inputPolicyBillingInfo()
	info.UserId = 8201
	info.TokenId = 8202
	info.TokenKey = "policy-refund-token"
	info.UserSetting = dto.UserSetting{BillingPreference: "wallet_only"}
	info.IsStream = true
	info.StreamStatus = relaycommon.NewStreamStatus()
	ctx := newEntitlementBillingContext()
	session, apiErr := NewBillingSession(ctx, info, 100)
	require.Nil(t, apiErr)
	info.Billing = session
	require.Error(t, session.Reserve(700)) // Wallet has enough; token does not. Funding must roll back.
	quota, err := model.GetUserQuota(8201, true)
	require.NoError(t, err)
	assert.Equal(t, 900, quota)
	failure := types.NewOpenAIError(errors.New("upstream failed before payload"), types.ErrorCodeBadResponse, 502)
	state, err := FinalizeTextBilling(ctx, info, nil, failure)
	require.NoError(t, err)
	assert.Equal(t, relaycommon.BillingRefunded, state)
	_, err = FinalizeTextBilling(ctx, info, nil, failure)
	require.NoError(t, err)
	require.Eventually(t, func() bool { quota, e := model.GetUserQuota(8201, true); return e == nil && quota == 1000 }, time.Second, 5*time.Millisecond)
	var token model.Token
	require.NoError(t, model.DB.First(&token, 8202).Error)
	assert.Equal(t, 500, token.RemainQuota)
	var count int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("user_id = ?", 8201).Count(&count).Error)
	assert.Zero(t, count)
}

// TestInputPolicyResponsesRetainsRealCache preserves native Responses input details through billing recovery.
func TestInputPolicyResponsesRetainsRealCache(t *testing.T) {
	raw := &dto.Usage{InputTokens: 100, OutputTokens: 10, InputTokensDetails: &dto.InputTokenDetails{CachedTokens: 40}}
	client := &dto.Usage{BillingUsage: dto.NewOpenAIResponsesBillingUsage(raw)}
	recovered := effectiveBillingUsage(relayUsage(client))
	require.NotNil(t, recovered)
	assert.Equal(t, 40, recovered.PromptTokensDetails.CachedTokens)
	info := inputPolicyBillingInfo()
	info.CacheUsageSimulation.Presence = "present"
	billed := applyContextTruncationBilling(newEntitlementBillingContext(), info, rootUsage(recovered))
	assert.Equal(t, 40, billed.PromptTokensDetails.CachedTokens)
	assert.Equal(t, 100, raw.InputTokens)
	assert.Zero(t, raw.PromptTokensDetails.CachedTokens)
}
