package common

import (
	"net/url"

	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/relay/contexttruncate"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/model_setting"
	hosttypes "github.com/QuantumNous/new-api/types"
)

type HistoryTurnLimitAudit = contexttruncate.HistoryTurnLimitAudit

// HistoryTurnLimitSkipReason checks the final upstream request rather than the client route.
func (info *RelayInfo) HistoryTurnLimitSkipReason(target string) string {
	if info == nil || info.ChannelOtherSettings.HistoryTurnLimit <= 0 {
		return ""
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return "unsupported_endpoint"
	}
	switch parsed.Path {
	case "/v1/responses/compact":
		return "compact_endpoint"
	case "/v1/responses":
	default:
		return "unsupported_endpoint"
	}
	if info.GetFinalRequestRelayFormat() != types.RelayFormatOpenAIResponses {
		return "unsupported_format"
	}
	passThrough := model_setting.GetGlobalSettings().PassThroughRequestEnabled || info.ChannelSetting.PassThroughBodyEnabled
	if plan := info.ChannelRoutePlan; plan != nil && (plan.RouteMode == hosttypes.ChannelRouteModeNormalized || plan.RouteMode == hosttypes.ChannelRouteModeConverted) {
		passThrough = false
	}
	if passThrough {
		return "pass_through"
	}
	return ""
}

// ApplyHistoryTurnLimit records fixed skip reasons and leaves bypassed bytes untouched.
func (info *RelayInfo) ApplyHistoryTurnLimit(body []byte, target string) []byte {
	if info == nil || info.ChannelOtherSettings.HistoryTurnLimit <= 0 {
		return body
	}
	if reason := info.HistoryTurnLimitSkipReason(target); reason != "" {
		info.HistoryTurnLimit = &HistoryTurnLimitAudit{Limit: info.ChannelOtherSettings.HistoryTurnLimit, Reason: reason}
		return body
	}
	trimmed, audit := contexttruncate.TrimResponsesHistory(body, info.ChannelOtherSettings.HistoryTurnLimit)
	info.HistoryTurnLimit = &audit
	return trimmed
}

// ContextTruncationState belongs to one upstream attempt, never the original request.
type ContextTruncationState struct {
	Enabled           bool                      `json:"enabled"`
	Rule              dto.ContextTruncationRule `json:"-"`
	Source            string                    `json:"source"`
	Model             string                    `json:"model"`
	Before            int                       `json:"before"`
	After             int                       `json:"after"`
	BudgetBefore      int                       `json:"budget_before,omitempty"`
	BudgetAfter       int                       `json:"budget_after,omitempty"`
	Budget            int                       `json:"budget"`
	RemovedTurns      int                       `json:"removed_turns"`
	RemovedMessages   int                       `json:"removed_messages"`
	Applied           bool                      `json:"applied"`
	Reason            string                    `json:"reason,omitempty"`
	Billed            int                       `json:"billed,omitempty"`
	Upstream          int                       `json:"upstream,omitempty"`
	Reported          int64                     `json:"reported,omitempty"`
	ClientUsageReason string                    `json:"client_usage_reason,omitempty"`
	clientUsage       clientContextUsage
}
