package service

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
)

const (
	ErrorCodeChannelKeyConcurrencyBusy   = "channel_key_concurrency_busy"
	channelKeyConcurrencyRequestLeaseKey = "channel_key_concurrency_lease"
	channelKeyConcurrencyBusyKey         = "channel_key_concurrency_busy"
	channelKeyConcurrencyWait            = 150 * time.Millisecond
)

// SelectChannelKeyWithConcurrencyForRequest selects a channel key and holds its configured concurrency slot.
func SelectChannelKeyWithConcurrencyForRequest(c *gin.Context, channel *model.Channel, upstreamModel string, keyIndex *int, excluded map[string]struct{}) (string, int, *types.NewAPIError) {
	ReleaseChannelKeyConcurrencyLease(c)
	if ChannelKeyConcurrencyBusy(c) && c.Writer != nil {
		if writer, ok := c.Writer.(interface{ Unwrap() http.ResponseWriter }); !ok || writer.Unwrap() != nil {
			c.Writer.Header().Del("Retry-After")
		}
	}

	if channel.ChannelInfo.KeyConcurrencyLimit <= 0 {
		key, index, apiErr := selectChannelKeyWithoutConcurrency(c, channel, upstreamModel, keyIndex, excluded)
		if apiErr == nil {
			c.Set(channelKeyConcurrencyBusyKey, false)
		}
		return key, index, apiErr
	}

	keys := channel.GetKeys()
	if keyIndex != nil && !channel.ChannelInfo.IsMultiKey {
		return "", 0, types.NewError(errors.New("key_index is only supported for multi-key channels"), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}
	if keyIndex != nil && (*keyIndex < 0 || *keyIndex >= len(keys)) {
		return "", 0, types.NewError(errors.New("key_index is out of range"), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}
	if len(keys) == 0 {
		return selectChannelKeyWithoutConcurrency(c, channel, upstreamModel, keyIndex, excluded)
	}

	for waitAttempt := range 2 {
		busyKeys := make(map[string]struct{})
		for range len(keys) {
			key, index, apiErr := selectChannelKeyWithoutConcurrency(c, channel, upstreamModel, keyIndex, mergeChannelKeyExclusions(excluded, busyKeys))
			if apiErr != nil {
				if len(busyKeys) == 0 {
					return "", 0, apiErr
				}
				break
			}

			lease, acquired, err := AcquireChannelKeyConcurrency(context.Background(), channel.Id, key, channel.ChannelInfo.KeyConcurrencyLimit)
			if err != nil {
				return "", 0, ChannelKeyConcurrencyBusyError(c)
			}
			if acquired {
				if c.Request != nil && c.Request.Context().Err() != nil {
					lease.Release()
					return "", 0, types.NewErrorWithStatusCode(c.Request.Context().Err(), types.ErrorCodeBadResponse, http.StatusRequestTimeout, types.ErrOptionWithSkipRetry())
				}
				c.Set(channelKeyConcurrencyBusyKey, false)
				c.Set(channelKeyConcurrencyRequestLeaseKey, lease)
				return key, index, nil
			}
			busyKeys[MultiKeyFingerprint(key)] = struct{}{}
			if keyIndex != nil {
				break
			}
		}
		if len(busyKeys) == 0 {
			break
		}
		if waitAttempt == 0 {
			timer := time.NewTimer(channelKeyConcurrencyWait)
			select {
			case <-c.Request.Context().Done():
				timer.Stop()
				return "", 0, types.NewErrorWithStatusCode(c.Request.Context().Err(), types.ErrorCodeBadResponse, http.StatusRequestTimeout, types.ErrOptionWithSkipRetry())
			case <-timer.C:
			}
		}
	}
	return "", 0, ChannelKeyConcurrencyBusyError(c)
}

func selectChannelKeyWithoutConcurrency(c *gin.Context, channel *model.Channel, upstreamModel string, keyIndex *int, excluded map[string]struct{}) (string, int, *types.NewAPIError) {
	if keyIndex == nil {
		key, index, apiErr := SelectChannelKeyForRequest(c, channel, upstreamModel, excluded)
		return key, index, apiErr
	}
	if !channel.ChannelInfo.IsMultiKey {
		return "", 0, types.NewError(errors.New("key_index is only supported for multi-key channels"), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}
	keys := channel.GetKeys()
	if *keyIndex < 0 || *keyIndex >= len(keys) {
		return "", 0, types.NewError(errors.New("key_index is out of range"), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}
	return keys[*keyIndex], *keyIndex, nil
}

func mergeChannelKeyExclusions(excluded, busy map[string]struct{}) map[string]struct{} {
	merged := make(map[string]struct{}, len(excluded)+len(busy))
	for fingerprint := range excluded {
		merged[fingerprint] = struct{}{}
	}
	for fingerprint := range busy {
		merged[fingerprint] = struct{}{}
	}
	return merged
}

func ChannelKeyConcurrencyBusyError(c *gin.Context) *types.NewAPIError {
	if c == nil {
		return types.NewErrorWithStatusCode(errors.New("channel key concurrency limit reached"), ErrorCodeChannelKeyConcurrencyBusy, http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
	}
	FinishChannelKeyProbe(c, false)
	c.Set(channelKeyConcurrencyBusyKey, true)
	if c.Writer != nil {
		if writer, ok := c.Writer.(interface{ Unwrap() http.ResponseWriter }); !ok || writer.Unwrap() != nil {
			c.Header("Retry-After", "1")
		}
	}
	return types.NewErrorWithStatusCode(errors.New("channel key concurrency limit reached"), ErrorCodeChannelKeyConcurrencyBusy, http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
}

// ChannelKeyConcurrencyRequestContext returns the context that owns the selected upstream key.
func ChannelKeyConcurrencyRequestContext(c *gin.Context) context.Context {
	if c == nil || c.Request == nil {
		return context.Background()
	}
	requestContext := c.Request.Context()
	if value, exists := c.Get(channelKeyConcurrencyRequestLeaseKey); exists {
		if lease, ok := value.(*ChannelKeyConcurrencyLease); ok && lease != nil && lease.Context() != nil {
			linkedContext, cancel := context.WithCancel(requestContext)
			stopLeaseCancellation := context.AfterFunc(lease.Context(), cancel)
			context.AfterFunc(linkedContext, func() { stopLeaseCancellation() })
			return linkedContext
		}
	}
	return requestContext
}

// ChannelKeyConcurrencyLeaseLost reports that a selected key lease expired unexpectedly.
func ChannelKeyConcurrencyLeaseLost(c *gin.Context) bool {
	if c == nil {
		return false
	}
	value, exists := c.Get(channelKeyConcurrencyRequestLeaseKey)
	lease, _ := value.(*ChannelKeyConcurrencyLease)
	return exists && lease != nil && lease.Lost()
}

// ChannelKeyConcurrencyBusy reports that key saturation caused channel selection to fail.
func ChannelKeyConcurrencyBusy(c *gin.Context) bool {
	return c != nil && c.GetBool(channelKeyConcurrencyBusyKey)
}

// TakeChannelKeyConcurrencyLease transfers a selected key lease to a longer-lived owner.
func TakeChannelKeyConcurrencyLease(c *gin.Context) *ChannelKeyConcurrencyLease {
	if c == nil {
		return nil
	}
	value, exists := c.Get(channelKeyConcurrencyRequestLeaseKey)
	lease, _ := value.(*ChannelKeyConcurrencyLease)
	if !exists || lease == nil {
		return nil
	}
	c.Set(channelKeyConcurrencyRequestLeaseKey, nil)
	return lease
}

// ChannelKeyConcurrencyLeaseActive reports whether the request still owns a live lease.
func ChannelKeyConcurrencyLeaseActive(c *gin.Context) bool {
	if c == nil {
		return false
	}
	value, exists := c.Get(channelKeyConcurrencyRequestLeaseKey)
	lease, _ := value.(*ChannelKeyConcurrencyLease)
	if !exists || lease == nil || lease.Lost() {
		return false
	}
	leaseContext := lease.Context()
	return leaseContext != nil && leaseContext.Err() == nil
}

// ReleaseChannelKeyConcurrencyLease releases a request-owned lease.
func ReleaseChannelKeyConcurrencyLease(c *gin.Context) {
	if c == nil {
		return
	}
	value, exists := c.Get(channelKeyConcurrencyRequestLeaseKey)
	lease, _ := value.(*ChannelKeyConcurrencyLease)
	if !exists || lease == nil {
		return
	}
	lease.Release()
	c.Set(channelKeyConcurrencyRequestLeaseKey, nil)
}
