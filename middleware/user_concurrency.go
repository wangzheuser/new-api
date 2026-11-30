package middleware

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/setting"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
)

const leaseDuration = 30 * time.Second
const userConcurrencyReleaseKey = "user_concurrency_release"

var activeUserRequests = struct {
	sync.Mutex
	counts map[int]int
}{counts: make(map[int]int)}

var acquireUserSlot = redis.NewScript(`
local now=redis.call('TIME')
local ms=now[1]*1000+math.floor(now[2]/1000)
redis.call('ZREMRANGEBYSCORE',KEYS[1],'-inf',ms)
if redis.call('ZCARD',KEYS[1])>=tonumber(ARGV[1]) then return 0 end
redis.call('ZADD',KEYS[1],ms+ARGV[3],ARGV[2])
redis.call('PEXPIRE',KEYS[1],ARGV[3])
return 1`)
var renewUserSlot = redis.NewScript(`
local now=redis.call('TIME')
local ms=now[1]*1000+math.floor(now[2]/1000)
local expiry=redis.call('ZSCORE',KEYS[1],ARGV[1])
if not expiry or tonumber(expiry)<=ms then return 0 end
redis.call('ZADD',KEYS[1],ms+ARGV[2],ARGV[1])
redis.call('PEXPIRE',KEYS[1],ARGV[2])
return 1`)

func userConcurrencyGate(next gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithCancel(c.Request.Context())
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		id := c.GetInt("id")
		limit := setting.UserConcurrencyLimit(common.GetContextKeyString(c, constant.ContextKeyUserGroup), common.GetContextKeyInt(c, constant.ContextKeyUserConcurrencyLimit))
		release, err := reserveUserRequest(c, id, limit, cancel)
		if err != nil {
			logger.LogError(c.Request.Context(), "user concurrency check failed: "+err.Error())
			abortWithOpenAiMessage(c, http.StatusServiceUnavailable, "concurrency_check_failed")
			return
		}
		if release == nil {
			abortWithOpenAiMessage(c, http.StatusTooManyRequests, i18n.T(c, i18n.MsgUserConcurrencyLimit), "user_concurrency_limit_exceeded")
			return
		}
		release = sync.OnceFunc(release)
		c.Set(userConcurrencyReleaseKey, release)
		defer release()
		next(c)
	}
}

func reserveUserRequest(c *gin.Context, id, limit int, cancelRequest context.CancelFunc) (func(), error) {
	if !common.RedisEnabled {
		activeUserRequests.Lock()
		defer activeUserRequests.Unlock()
		if activeUserRequests.counts[id] >= limit {
			return nil, nil
		}
		activeUserRequests.counts[id]++
		return func() {
			activeUserRequests.Lock()
			defer activeUserRequests.Unlock()
			activeUserRequests.counts[id]--
			if activeUserRequests.counts[id] == 0 {
				delete(activeUserRequests.counts, id)
			}
		}, nil
	}
	client := common.RDB
	if client == nil {
		return nil, errors.New("Redis is unavailable")
	}
	key := "relay:concurrency:user:" + strconv.Itoa(id)
	member := common.GetUUID()
	keys := []string{key}
	ctx, stopRenewal := context.WithCancel(c.Request.Context())
	allowed, err := acquireUserSlot.Run(ctx, client, keys, limit, member, leaseDuration.Milliseconds()).Int()
	if err != nil || allowed != 1 {
		stopRenewal()
		return nil, err
	}
	go func() {
		ticker := time.NewTicker(leaseDuration / 3)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				refresh, stop := context.WithTimeout(ctx, leaseDuration/3)
				ok, err := renewUserSlot.Run(refresh, client, keys, member, leaseDuration.Milliseconds()).Int()
				stop()
				if err != nil || ok != 1 {
					if ctx.Err() == nil {
						cancelRequest()
					}
					return
				}
			}
		}
	}()
	return func() {
		stopRenewal()
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if err := client.ZRem(cleanup, key, member).Err(); err != nil {
			logger.LogError(cleanup, "user concurrency release failed: "+err.Error())
		}
	}, nil
}
