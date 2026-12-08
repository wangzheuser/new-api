package common

import (
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"math/rand/v2"
)

// CacheUsageState holds immutable settings and monotonic raw upstream facts for one attempt.
type CacheUsageState struct {
	Policy   dto.CacheUsageSimulationPolicy `json:"-"`
	Samples  [2]int                         `json:"-"`
	Source   string                         `json:"source"`
	Presence string                         `json:"presence"`
	HasInput bool                           `json:"-"`
	Input    int                            `json:"-"`
	HasCache bool                           `json:"-"`
	Reason   string                         `json:"reason,omitempty"`
	Applied  bool                           `json:"applied"`
	Creation int                            `json:"creation"`
	Read     int                            `json:"read"`
	Billed   int                            `json:"billed"`
	Context  *CacheUsageContext             `json:"-"`
	Matched  int                            `json:"matched,omitempty"`
	State    string                         `json:"state,omitempty"`
	Update   string                         `json:"update,omitempty"`
	Identity string                         `json:"identity,omitempty"`
}

// CachePrefixPoint identifies a cached input range without retaining its content.
type CachePrefixPoint struct {
	Bytes  int    `json:"bytes"`
	Tokens int    `json:"tokens"`
	Hash   string `json:"hash"`
}

// CacheUsageContext is an attempt-local snapshot of the final upstream input.
type CacheUsageContext struct {
	Key          string
	Prefix       []byte
	Points       []CachePrefixPoint
	Version      string
	MatchedBytes int
	CommitBytes  int
	CommitTokens int
	Committed    bool
}

// InitInputPolicyState resets only attempt state; the request's independent samples survive retry.
func (info *RelayInfo) InitInputPolicyState() {
	info.ContextTruncation = nil
	info.HistoryTurnLimit = nil
	info.ValidateInputPolicyBody = nil
	info.CacheUsageSimulation = nil
	channelPolicy := info.ChannelOtherSettings.CacheUsageSimulation
	var rootPolicy *dto.CacheUsageSimulationPolicy
	if channelPolicy != nil {
		rootPolicy = &dto.CacheUsageSimulationPolicy{
			ForceDisabled:          channelPolicy.ForceDisabled,
			Enabled:                channelPolicy.Enabled,
			Mode:                   channelPolicy.Mode,
			CreationTriggerPercent: channelPolicy.CreationTriggerPercent,
			ReadTriggerPercent:     channelPolicy.ReadTriggerPercent,
			CreationTokenPercent:   channelPolicy.CreationTokenPercent,
			ReadTokenPercent:       channelPolicy.ReadTokenPercent,
		}
	}
	p, source, enabled := model_setting.ResolveCacheUsageSimulation(rootPolicy)
	if !enabled {
		return
	}
	if info.CacheUsageSamples == nil {
		samples := [2]int{rand.IntN(100), rand.IntN(100)}
		info.CacheUsageSamples = &samples
	}
	info.CacheUsageSimulation = &CacheUsageState{Policy: p, Source: source, Samples: *info.CacheUsageSamples, Presence: "unknown"}
}
