package service

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
)

const recordKeyCooldown = `
local old = redis.call('GET', KEYS[1])
local n = 1
local previousUntil = 0
local previousFailures = 0
if old then
    local ok, v = pcall(cjson.decode, old)
    if ok then previousFailures = tonumber(v.failures or 0); previousUntil = tonumber(v.disabled_until or 0) end
end
local v = cjson.decode(ARGV[1])
local now = tonumber(ARGV[2])
local delay
if previousUntil > now then
    n = math.max(previousFailures, 1)
    delay = previousUntil-now
    if tonumber(ARGV[4]) > now then delay = math.max(delay, tonumber(ARGV[4])-now) end
else
    n = math.min(previousFailures+1, 32)
    delay = math.min(tonumber(ARGV[3]) * 2^(n-1), 86400)
    if tonumber(ARGV[4]) > now then delay = tonumber(ARGV[4])-now
    else delay = math.min(math.ceil(delay * (1+tonumber(ARGV[5]))), 86400) end
end
delay = math.max(delay, 1)
v.failures=n; v.disabled_until=now+delay; v.recover_at=now+delay
redis.call('SET', KEYS[1], cjson.encode(v), 'EX', delay+86400)
return v.disabled_until`

const acquireKeyProbe = `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
if redis.call('SET', KEYS[2], ARGV[2], 'NX', 'EX', 60) then return 1 end
return 0`

const finishKeyProbe = `
if redis.call('GET', KEYS[2]) ~= ARGV[2] then return 0 end
if ARGV[3] == '1' and redis.call('GET', KEYS[1]) == ARGV[1] then redis.call('DEL', KEYS[1]) end
return redis.call('DEL', KEYS[2])`

const renewKeyProbe = `
if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('EXPIRE', KEYS[1], 60) end
return 0`

type keyCooldownRecord struct {
	name, raw string
	info      dto.MultiKeyTemporaryDisableInfo
}

type channelKeyProbe struct {
	client  *redis.Client
	records []keyCooldownRecord
	token   string
	once    sync.Once
	stop    chan struct{}
	done    chan struct{}
}

// writeMultiKeyCooldown atomically advances failure history without shortening a provider reset hint.
func writeMultiKeyCooldown(channel *model.Channel, key string, d MultiKeyDecision, reason string) {
	if !common.RedisEnabled || common.RDB == nil {
		return
	}
	name := multiKeyTemporaryDisableKey(channel.Id, key)
	info := dto.MultiKeyTemporaryDisableInfo{StatusCode: d.StatusCode, Reason: reason, Scope: multiKeyScopeKey, Model: d.Model, Category: d.Category, Source: d.Source, Version: common.NewRequestId(), KeyFingerprint: MultiKeyFingerprint(key)}
	raw, err := common.Marshal(info)
	if err != nil {
		common.SysError("failed to encode key cooldown")
		return
	}
	_, err = common.RDB.Eval(context.Background(), recordKeyCooldown, []string{name}, string(raw), time.Now().Unix(), effectiveMultiKeyAutoDisableConfig(channel).TemporaryDisableMinutes*60, d.RecoverAt, rand.Float64()*0.1).Result()
	if err != nil {
		logChannelAutoDisableRedisError(err)
	}
}

// loadKeyCooldownRecords reads the whole-key cooldown for one credential.
func loadKeyCooldownRecords(channel *model.Channel, key string) ([]keyCooldownRecord, error) {
	if !common.RedisEnabled || common.RDB == nil {
		return nil, nil
	}
	if channel == nil {
		return nil, nil
	}
	names := []string{multiKeyTemporaryDisableKey(channel.Id, key)}
	values, err := common.RDB.MGet(context.Background(), names...).Result()
	if err != nil {
		logChannelAutoDisableRedisError(err)
		return nil, err
	}
	var records []keyCooldownRecord
	for i, v := range values {
		raw, ok := v.(string)
		if !ok {
			continue
		}
		var info dto.MultiKeyTemporaryDisableInfo
		if common.UnmarshalJsonStr(raw, &info) != nil {
			continue
		}
		if info.Scope == "" {
			info.Scope = "key"
		}
		records = append(records, keyCooldownRecord{name: names[i], raw: raw, info: info})
	}
	return records, nil
}

// ChannelKeyReadyForReconnect excludes cooling keys and keys awaiting a recovery probe.
func ChannelKeyReadyForReconnect(channel *model.Channel, key string) bool {
	if !common.AutomaticDisableChannelEnabled || !channel.GetAutoBan() {
		return true
	}
	records, err := loadKeyCooldownRecords(channel, key)
	return err == nil && len(records) == 0
}

// SelectChannelKeyForRequest selects a ready key or leases one half-open recovery attempt.
func SelectChannelKeyForRequest(c *gin.Context, channel *model.Channel, upstreamModel string, excluded map[string]struct{}) (string, int, *types.NewAPIError) {
	FinishChannelKeyProbe(c, false)
	if !channel.ChannelInfo.IsMultiKey {
		return channel.GetNextEnabledKey()
	}
	indexes := make(map[int]struct{})
	keys := channel.GetKeys()
	for i, key := range keys {
		if _, ok := excluded[MultiKeyFingerprint(key)]; ok {
			indexes[i] = struct{}{}
		}
	}
	if !channel.GetAutoBan() || !common.AutomaticDisableChannelEnabled {
		return channel.GetNextEnabledKeyExcluding(indexes)
	}
	for len(indexes) < len(keys) {
		key, index, apiErr := channel.GetNextEnabledKeyExcluding(indexes)
		if apiErr != nil {
			return "", 0, apiErr
		}
		records, readErr := loadKeyCooldownRecords(channel, key)
		if readErr != nil || len(records) == 0 {
			return key, index, nil
		}
		blocked := false
		for _, r := range records {
			if r.info.DisabledUntil > time.Now().Unix() {
				blocked = true
			}
		}
		if blocked {
			indexes[index] = struct{}{}
			continue
		}
		leaseUnavailable := false
		p := &channelKeyProbe{client: common.RDB, token: common.NewRequestId(), stop: make(chan struct{}), done: make(chan struct{})}
		for _, r := range records {
			ok, err := p.client.Eval(c.Request.Context(), acquireKeyProbe, []string{r.name, r.name + ":probe"}, r.raw, p.token).Int()
			if err != nil {
				logChannelAutoDisableRedisError(err)
				leaseUnavailable = true
			}
			if err != nil || ok != 1 {
				blocked = true
				break
			}
			p.records = append(p.records, r)
		}
		if blocked {
			for _, r := range p.records {
				_, _ = p.client.Eval(context.Background(), finishKeyProbe, []string{r.name, r.name + ":probe"}, r.raw, p.token, "0").Result()
			}
			if leaseUnavailable {
				return key, index, nil // Redis 故障时保留请求内排除，不阻断可用密钥。
			}
			indexes[index] = struct{}{}
			continue
		}
		c.Set(string(constant.ContextKeyChannelKeyProbe), p)
		go p.renew(c.Request.Context())
		return key, index, nil
	}
	return "", 0, types.NewError(fmt.Errorf("no enabled keys"), types.ErrorCodeChannelNoAvailableKey)
}

// renew keeps a recovery lease alive only for the lifetime of its owning request.
func (p *channelKeyProbe) renew(ctx context.Context) {
	defer close(p.done)
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-ctx.Done():
			// 取消请求只释放自身租约，不将取消误记为恢复成功。
			for _, r := range p.records {
				_, _ = p.client.Eval(context.Background(), finishKeyProbe, []string{r.name, r.name + ":probe"}, r.raw, p.token, "0").Result()
			}
			return
		case <-ticker.C:
			for _, r := range p.records {
				if _, err := p.client.Eval(ctx, renewKeyProbe, []string{r.name + ":probe"}, p.token).Result(); err != nil {
					logChannelAutoDisableRedisError(err)
				}
			}
		}
	}
}

// FinishChannelKeyProbe releases an attempt and clears only the state version it actually tested.
func FinishChannelKeyProbe(c *gin.Context, success bool) {
	value, ok := c.Get(string(constant.ContextKeyChannelKeyProbe))
	if !ok {
		return
	}
	p, ok := value.(*channelKeyProbe)
	if !ok || p == nil {
		return
	}
	p.once.Do(func() {
		close(p.stop)
		<-p.done
		flag := "0"
		if success {
			flag = "1"
		}
		for _, r := range p.records {
			if _, err := p.client.Eval(context.Background(), finishKeyProbe, []string{r.name, r.name + ":probe"}, r.raw, p.token, flag).Result(); err != nil {
				logChannelAutoDisableRedisError(err)
			}
		}
	})
	c.Set(string(constant.ContextKeyChannelKeyProbe), nil)
}

// LoadMultiKeyCooldowns returns whole-key cooldowns for management.
func LoadMultiKeyCooldowns(channelID int, key string) []dto.MultiKeyTemporaryDisableInfo {
	if !common.RedisEnabled || common.RDB == nil {
		return nil
	}
	var out []dto.MultiKeyTemporaryDisableInfo
	patterns := []string{multiKeyTemporaryDisableKey(channelID, key) + "*"}
	for _, pattern := range patterns {
		var cursor uint64
		for {
			names, next, err := common.RDB.Scan(context.Background(), cursor, pattern, 100).Result()
			if err != nil {
				logChannelAutoDisableRedisError(err)
				return out
			}
			for _, name := range names {
				if strings.HasSuffix(name, ":probe") {
					continue
				}
				// Legacy key:model entries are intentionally ignored by the two-scope policy.
				if strings.Contains(name, ":model:") {
					continue
				}
				raw, err := common.RDB.Get(context.Background(), name).Result()
				if err != nil {
					continue
				}
				var info dto.MultiKeyTemporaryDisableInfo
				if common.UnmarshalJsonStr(raw, &info) != nil {
					continue
				}
				if info.Scope == "" {
					info.Scope = "key"
				}
				info.State = "cooling"
				if info.DisabledUntil <= time.Now().Unix() {
					info.State = "pending_probe"
				}
				out = append(out, info)
			}
			cursor = next
			if cursor == 0 {
				break
			}
		}
	}
	return out
}

// ClearMultiKeyModelCooldown remains as a compatibility alias and clears the whole key.
func ClearMultiKeyModelCooldown(channelID int, key, upstreamModel string) error {
	_, err := ClearMultiKeyCooldowns(channelID, []string{key})
	return err
}
