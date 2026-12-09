package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/go-redis/redis/v8"
	"github.com/google/uuid"
)

const (
	channelKeyConcurrencyLeaseDuration = 60 * time.Second
	channelKeyConcurrencyRenewInterval = 20 * time.Second
	channelKeyConcurrencyRedisTimeout  = 2 * time.Second
)

var acquireChannelKeyConcurrencyScript = redis.NewScript(`
local redis_time = redis.call('TIME')
local now_ms = tonumber(redis_time[1]) * 1000 + math.floor(tonumber(redis_time[2]) / 1000)
local lease_ms = tonumber(ARGV[2])
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now_ms)
if redis.call('ZCARD', KEYS[1]) >= tonumber(ARGV[1]) then return 0 end
redis.call('ZADD', KEYS[1], now_ms + lease_ms, ARGV[3])
redis.call('PEXPIRE', KEYS[1], lease_ms)
return 1`)

var renewChannelKeyConcurrencyScript = redis.NewScript(`
local redis_time = redis.call('TIME')
local now_ms = tonumber(redis_time[1]) * 1000 + math.floor(tonumber(redis_time[2]) / 1000)
local lease_ms = tonumber(ARGV[1])
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now_ms)
if not redis.call('ZSCORE', KEYS[1], ARGV[2]) then return 0 end
redis.call('ZADD', KEYS[1], 'XX', now_ms + lease_ms, ARGV[2])
redis.call('PEXPIRE', KEYS[1], lease_ms)
return 1`)

// ChannelKeyConcurrencyLease holds one channel-key concurrency slot.
type ChannelKeyConcurrencyLease struct {
	ctx    context.Context
	cancel context.CancelFunc
	client *redis.Client
	key    string
	member string
	stop   chan struct{}
	done   chan struct{}

	releaseOnce sync.Once
	removeOnce  sync.Once
	stateMu     sync.Mutex
	released    bool
	lost        atomic.Bool
}

// AcquireChannelKeyConcurrency acquires a concurrency slot for a channel key.
func AcquireChannelKeyConcurrency(ctx context.Context, channelID int, key string, limit int) (*ChannelKeyConcurrencyLease, bool, error) {
	if ctx == nil {
		return nil, false, errors.New("channel key concurrency requires a non-nil context")
	}

	leaseContext, cancel := context.WithCancel(ctx)
	if limit <= 0 {
		return &ChannelKeyConcurrencyLease{ctx: leaseContext, cancel: cancel}, true, nil
	}
	if common.RDB == nil {
		cancel()
		return nil, false, errors.New("Redis client is not initialized for channel key concurrency")
	}

	client := common.RDB
	redisKey := fmt.Sprintf("newapi:channel-key-concurrency:v1:{%d}:%s", channelID, MultiKeyFingerprint(key))
	member := uuid.NewString()
	acquireContext, acquireCancel := context.WithTimeout(ctx, channelKeyConcurrencyRedisTimeout)
	defer acquireCancel()
	acquired, err := acquireChannelKeyConcurrencyScript.Run(acquireContext, client, []string{redisKey}, limit, channelKeyConcurrencyLeaseDuration.Milliseconds(), member).Int()
	if err != nil {
		cancel()
		cleanupContext, cleanupCancel := context.WithTimeout(context.Background(), channelKeyConcurrencyRedisTimeout)
		_ = client.ZRem(cleanupContext, redisKey, member).Err()
		cleanupCancel()
		return nil, false, fmt.Errorf("acquire channel key concurrency lease: %w", err)
	}
	if acquired != 1 {
		cancel()
		return nil, false, nil
	}

	lease := &ChannelKeyConcurrencyLease{
		ctx:    leaseContext,
		cancel: cancel,
		client: client,
		key:    redisKey,
		member: member,
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	go lease.renewLoop()
	return lease, true, nil
}

// Context returns the derived context for the work guarded by this lease.
func (lease *ChannelKeyConcurrencyLease) Context() context.Context {
	if lease == nil {
		return nil
	}
	return lease.ctx
}

// Lost reports whether Redis stopped renewing this lease before its owner released it.
func (lease *ChannelKeyConcurrencyLease) Lost() bool {
	return lease != nil && lease.lost.Load()
}

// Release releases the slot once and cancels the lease context.
func (lease *ChannelKeyConcurrencyLease) Release() {
	if lease == nil {
		return
	}
	lease.releaseOnce.Do(func() {
		lease.stateMu.Lock()
		lease.released = true
		lease.stateMu.Unlock()
		if lease.stop != nil {
			close(lease.stop)
			lease.cancel()
			<-lease.done
			lease.removeMember()
			return
		}
		lease.cancel()
	})
}

func (lease *ChannelKeyConcurrencyLease) renewLoop() {
	ticker := time.NewTicker(channelKeyConcurrencyRenewInterval)
	defer ticker.Stop()
	defer close(lease.done)

	for {
		select {
		case <-lease.stop:
			return
		case <-lease.ctx.Done():
			lease.removeMember()
			return
		case <-ticker.C:
			renewed, _ := lease.renew()
			if !renewed {
				lease.removeMember()
				return
			}
		}
	}
}

func (lease *ChannelKeyConcurrencyLease) renew() (bool, error) {
	ctx, cancel := context.WithTimeout(lease.ctx, channelKeyConcurrencyRedisTimeout)
	defer cancel()

	result, err := renewChannelKeyConcurrencyScript.Run(ctx, lease.client, []string{lease.key}, channelKeyConcurrencyLeaseDuration.Milliseconds(), lease.member).Int()
	if err != nil || result != 1 {
		lease.stateMu.Lock()
		released := lease.released || lease.ctx.Err() != nil
		if !released {
			lease.lost.Store(true)
		}
		lease.stateMu.Unlock()
		if !released {
			lease.cancel()
		}
		return false, err
	}
	return true, nil
}

func (lease *ChannelKeyConcurrencyLease) removeMember() {
	lease.removeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), channelKeyConcurrencyRedisTimeout)
		defer cancel()
		_ = lease.client.ZRem(ctx, lease.key, lease.member).Err()
	})
}
