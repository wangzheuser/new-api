package limiter

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAllowFallsBackToEvalAfterScriptFlush(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { assert.NoError(t, client.Close()) })
	limiter := &RedisLimiter{client: client}
	ctx := t.Context()
	opts := []Option{WithCapacity(2), WithRate(0)}
	allowed, err := limiter.Allow(ctx, "quota", opts...)
	require.NoError(t, err)
	require.True(t, allowed)

	require.NoError(t, client.ScriptFlush(ctx).Err())
	allowed, err = limiter.Allow(ctx, "quota", opts...)
	require.NoError(t, err)
	assert.True(t, allowed)
	allowed, err = limiter.Allow(ctx, "quota", opts...)
	require.NoError(t, err)
	assert.False(t, allowed)
}
