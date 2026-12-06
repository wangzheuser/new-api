package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/pkg/cachex"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/contexttruncate"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/samber/hot"
	"github.com/tidwall/gjson"
)

const cacheUsagePrefixTTL = 5 * time.Minute
const cacheUsagePrefixNamespace = "new-api:cache_usage_prefix:v1:"
const cacheUsagePrefixMaxPoints = 32

var cacheUsagePrefixNow = time.Now
var cacheUsagePrefixLocks [64]sync.Mutex
var cacheUsagePrefixMemory = cachex.NewHybridCache[string](cachex.HybridCacheConfig[string]{
	Namespace: cachex.Namespace(cacheUsagePrefixNamespace),
	Memory: func() *hot.HotCache[string, string] {
		return hot.NewHotCache[string, string](hot.LRU, 10_000).WithTTL(2 * cacheUsagePrefixTTL).WithJanitor().Build()
	},
})

var cacheUsagePrefixCAS = redis.NewScript(`
local current = redis.call('GET', KEYS[1]) or ''
if current ~= ARGV[1] then return 0 end
redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
return 1
`)

type cacheUsagePrefixRecord struct {
	Points    []relaycommon.CachePrefixPoint `json:"points"`
	ExpiresAt int64                          `json:"expires_at"`
}

// PrepareCacheUsageSimulation freezes cache visibility before sending the final request.
func PrepareCacheUsageSimulation(c *gin.Context, info *relaycommon.RelayInfo, body []byte, headers http.Header) {
	if info == nil || info.CacheUsageSimulation == nil || info.CacheUsageSimulation.Reason != "" {
		return
	}
	state := info.CacheUsageSimulation
	state.Context = nil
	if info.ChannelMeta == nil {
		state.Reason = "missing_cache_context"
		return
	}
	if len(body) > 8<<20 {
		state.Reason = "cache_context_too_large"
		return
	}
	var root map[string]any
	if err := common.UnmarshalWithNumbers(body, &root); err != nil {
		state.Reason = "invalid_cache_context"
		return
	}
	inputFields := 0
	for _, name := range []string{"messages", "input", "contents"} {
		if value, exists := root[name]; exists && value != nil {
			inputFields++
		} else {
			delete(root, name)
		}
	}
	if inputFields != 1 {
		state.Reason = "ambiguous_cache_context"
		return
	}
	// Check the same decoded values used for hashing, including duplicate-key resolution.
	canonical, err := common.Marshal(root)
	if err != nil {
		state.Reason = "invalid_cache_context"
		return
	}
	if len(canonical) > 8<<20 {
		state.Reason = "cache_context_too_large"
		return
	}
	field, reason := contexttruncate.Shape(canonical)
	if reason != "" {
		state.Reason = reason
		return
	}
	input := root[field]
	model := root["model"]
	delete(root, field)
	delete(root, "model")
	// Generation controls and client identity are outside the reusable prompt prefix.
	for _, key := range []string{"stream", "stream_options", "max_tokens", "max_completion_tokens", "max_output_tokens",
		"temperature", "top_p", "top_k", "frequency_penalty", "presence_penalty", "seed", "stop",
		"store", "include", "metadata", "client_metadata", "user", "safety_identifier", "prompt_cache_key", "prompt_cache_retention"} {
		delete(root, key)
	}
	for _, name := range []string{"generationConfig", "generation_config"} {
		if config, ok := root[name].(map[string]any); ok {
			for _, key := range []string{"maxOutputTokens", "temperature", "topP", "topK", "candidateCount", "stopSequences",
				"max_output_tokens", "top_p", "top_k", "candidate_count", "stop_sequences"} {
				delete(config, key)
			}
			if len(config) == 0 {
				delete(root, name)
			}
		}
	}
	var prefix []byte
	if len(root) > 0 {
		encoded, err := common.Marshal(root)
		if err != nil {
			state.Reason = "invalid_cache_context"
			return
		}
		prefix = append(encoded, '\n')
	}
	switch value := input.(type) {
	case string:
		if value == "" {
			state.Reason = "missing_cache_context"
			return
		}
		prefix = append(prefix, []byte(value)...)
	case []any:
		if len(value) == 0 {
			state.Reason = "missing_cache_context"
			return
		}
		for _, item := range value {
			encoded, err := common.Marshal(item)
			if err != nil {
				state.Reason = "invalid_cache_context"
				return
			}
			prefix = append(prefix, encoded...)
			prefix = append(prefix, '\n')
		}
	default:
		state.Reason = "invalid_cache_context"
		return
	}
	if len(prefix) > 8<<20 {
		state.Reason = "cache_context_too_large"
		return
	}
	identity, source := "", "content"
	if c != nil {
		if meta, ok := getChannelAffinityMeta(c); ok {
			identity, source = meta.CacheKey, "affinity"
		}
	}
	if identity == "" && c != nil && c.Request != nil {
		for _, name := range []string{"Session_id", "Session-Id", "Thread_id", "Thread-Id"} {
			if value := strings.TrimSpace(c.Request.Header.Get(name)); value != "" {
				identity, source = value, "header"
				break
			}
		}
	}
	if identity == "" {
		bodies := [][]byte{body}
		if c != nil {
			if stored, ok := c.Get(common.KeyBodyStorage); ok {
				if storage, ok := stored.(common.BodyStorage); ok && storage.Size() <= 8<<20 {
					if original, err := storage.Bytes(); err == nil {
						bodies = append(bodies, original)
					}
				}
			}
		}
		for _, candidate := range bodies {
			for _, path := range []string{"prompt_cache_key", "metadata.session_id", "metadata.user_id"} {
				if value := gjson.GetBytes(candidate, path); value.Type == gjson.String && value.String() != "" {
					identity, source = value.String(), "request"
					break
				}
			}
			if identity != "" {
				break
			}
		}
	}
	scopeHeaders := make(map[string][]string)
	for name, values := range headers {
		switch strings.ToLower(name) {
		case "accept", "content-type", "content-length", "user-agent", "x-request-id", "traceparent", "tracestate":
			continue
		}
		scopeHeaders[strings.ToLower(name)] = values
	}
	scope, err := common.Marshal([]any{info.UserId, info.TokenId, info.ChannelId, info.ApiKey,
		info.ChannelBaseUrl, info.ApiVersion, info.ChannelOtherSettings.AdvancedCustom, scopeHeaders,
		info.GetFinalRequestRelayFormat(), info.UpstreamModelName, model, identity})
	if err != nil {
		state.Reason = "invalid_cache_context"
		return
	}
	sum := sha256.Sum256(scope)
	key := cacheUsagePrefixNamespace + hex.EncodeToString(sum[:])
	state.Context = &relaycommon.CacheUsageContext{Key: key, Prefix: prefix}
	state.Identity = source
	raw, found, err := getCacheUsagePrefix(key)
	if err != nil {
		state.Reason = "cache_state_unavailable"
		var logContext context.Context
		if c != nil {
			logContext = c
		}
		logger.LogWarn(logContext, "cache usage simulation state read failed")
		return
	}
	state.State = "cold"
	if !found {
		return
	}
	state.Context.Version = raw
	record, err := decodeCacheUsagePrefix(raw)
	if err != nil {
		state.Reason = "invalid_cache_state"
		return
	}
	if record.ExpiresAt <= cacheUsagePrefixNow().UnixMilli() {
		state.State = "expired"
		return
	}
	state.Context.Points = record.Points
	state.State = "prefix_mismatch"
	if _, tokens := matchCacheUsagePrefix(prefix, record.Points); tokens > 0 {
		state.State = "warm"
	}
}

func getCacheUsagePrefix(key string) (string, bool, error) {
	if common.RedisEnabled {
		if common.RDB == nil {
			return "", false, fmt.Errorf("cache redis client is unavailable")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		raw, err := common.RDB.Get(ctx, key).Result()
		if err == redis.Nil {
			return "", false, nil
		}
		return raw, err == nil, err
	}
	return cacheUsagePrefixMemory.Get(key)
}

func decodeCacheUsagePrefix(raw string) (cacheUsagePrefixRecord, error) {
	var record cacheUsagePrefixRecord
	if len(raw) > 16<<10 || common.UnmarshalJsonStr(raw, &record) != nil || len(record.Points) == 0 || len(record.Points) > cacheUsagePrefixMaxPoints ||
		record.ExpiresAt <= 0 {
		return record, fmt.Errorf("invalid cache prefix record")
	}
	lastBytes, lastTokens := 0, 0
	for _, point := range record.Points {
		if point.Bytes <= lastBytes || point.Bytes > 8<<20 || point.Tokens < lastTokens || point.Tokens > math.MaxInt32 || len(point.Hash) != 64 {
			return record, fmt.Errorf("invalid cache prefix point")
		}
		if _, err := hex.DecodeString(point.Hash); err != nil {
			return record, fmt.Errorf("invalid cache prefix digest")
		}
		lastBytes, lastTokens = point.Bytes, point.Tokens
	}
	if lastTokens == 0 {
		return record, fmt.Errorf("empty cache prefix range")
	}
	return record, nil
}

func matchCacheUsagePrefix(prefix []byte, points []relaycommon.CachePrefixPoint) (bytes, tokens int) {
	hash := sha256.New()
	last := 0
	for _, point := range points {
		if point.Bytes > len(prefix) {
			break
		}
		hash.Write(prefix[last:point.Bytes])
		last = point.Bytes
		if hex.EncodeToString(hash.Sum(nil)) != point.Hash {
			break
		}
		bytes, tokens = point.Bytes, point.Tokens
	}
	return
}

func cacheUsagePrefixPoints(prefix []byte, end, tokens int, previous []relaycommon.CachePrefixPoint) []relaycommon.CachePrefixPoint {
	points := make([]relaycommon.CachePrefixPoint, 0, cacheUsagePrefixMaxPoints)
	matchedBytes, _ := matchCacheUsagePrefix(prefix, previous)
	for _, point := range previous {
		if point.Bytes > min(matchedBytes, end) {
			break
		}
		points = append(points, point)
	}
	last, lastTokens := 0, 0
	if len(points) > 0 {
		lastPoint := points[len(points)-1]
		last, lastTokens = lastPoint.Bytes, lastPoint.Tokens
	}
	if last >= end {
		return points
	}
	if len(points) == cacheUsagePrefixMaxPoints {
		// Retain the previous endpoint when extending so its exact range stays reusable.
		middle := len(points) / 2
		points = append(points[:middle], points[middle+1:]...)
	}
	count := cacheUsagePrefixMaxPoints - len(points)
	hash := sha256.New()
	hash.Write(prefix[:last])
	start := last
	for i := 1; i <= count; i++ {
		n := start + int(int64(end-start)*int64(i)/int64(count))
		if n <= last {
			continue
		}
		hash.Write(prefix[last:n])
		last = n
		points = append(points, relaycommon.CachePrefixPoint{Bytes: n, Tokens: lastTokens + int(int64(tokens-lastTokens)*int64(n-start)/int64(end-start)), Hash: hex.EncodeToString(hash.Sum(nil))})
	}
	return points
}

// commitCacheUsagePrefix publishes only successfully settled creation or refreshes.
func commitCacheUsagePrefix(c *gin.Context, info *relaycommon.RelayInfo) {
	if info == nil {
		return
	}
	state := info.CacheUsageSimulation
	if state == nil || state.Context == nil || state.Context.Key == "" || !state.Applied || info.IsChannelTest {
		return
	}
	snapshot := state.Context
	if snapshot.Committed {
		return
	}
	snapshot.Committed = true
	if snapshot.CommitBytes <= 0 || snapshot.CommitTokens <= 0 {
		return
	}
	if !common.RedisEnabled || common.RDB == nil {
		lock := &cacheUsagePrefixLocks[int(snapshot.Key[len(snapshot.Key)-1])%len(cacheUsagePrefixLocks)]
		lock.Lock()
		defer lock.Unlock()
	}
	for range 3 {
		raw, found, err := getCacheUsagePrefix(snapshot.Key)
		if err != nil {
			break
		}
		now := cacheUsagePrefixNow()
		next := cacheUsagePrefixRecord{Points: cacheUsagePrefixPoints(snapshot.Prefix, snapshot.CommitBytes, snapshot.CommitTokens, snapshot.Points),
			ExpiresAt: now.Add(cacheUsagePrefixTTL).UnixMilli()}
		if found {
			current, err := decodeCacheUsagePrefix(raw)
			if err != nil {
				break
			}
			if current.ExpiresAt > now.UnixMilli() {
				last := current.Points[len(current.Points)-1]
				matchedBytes, _ := matchCacheUsagePrefix(snapshot.Prefix, current.Points)
				if matchedBytes == last.Bytes {
					// Concurrent writes of the same range overlap; a late completion cannot shrink it.
					if last.Bytes > snapshot.CommitBytes || last.Tokens > snapshot.CommitTokens {
						next.Points = current.Points
					}
				} else if raw != snapshot.Version || state.Creation == 0 {
					state.Update = "state_changed"
					return
				}
			} else if state.Creation == 0 {
				state.Update = "expired"
				return
			}
		} else if state.Creation == 0 {
			state.Update = "expired"
			return
		}
		encoded, err := common.Marshal(next)
		if err != nil {
			break
		}
		// Keep expired digests briefly for diagnostics; they are never eligible for reads.
		if common.RedisEnabled && common.RDB != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			changed, err := cacheUsagePrefixCAS.Run(ctx, common.RDB, []string{snapshot.Key}, raw, string(encoded), (2 * cacheUsagePrefixTTL).Milliseconds()).Int()
			cancel()
			if err != nil {
				break
			}
			if changed == 0 {
				continue
			}
		} else if err := cacheUsagePrefixMemory.SetWithTTL(snapshot.Key, string(encoded), 2*cacheUsagePrefixTTL); err != nil {
			break
		}
		state.Update = "stored"
		return
	}
	state.Update = "unavailable"
	var logContext context.Context
	if c != nil {
		logContext = c
	}
	logger.LogWarn(logContext, "cache usage simulation state update failed")
}
