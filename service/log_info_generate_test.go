package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGenerateTextOtherInfoIncludesResponseOverrideAudit verifies the complete response decision remains admin-only and serializable.
func TestGenerateTextOtherInfoIncludesResponseOverrideAudit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Set("use_channel", []string{"17"})
	startTime := time.Unix(1_700_000_000, 0)
	semantics := relaycommon.ResponseSemantics{
		Response: relaycommon.ResponseSemanticSummary{
			TransportStatus: relaycommon.ResponseTransportSuccess,
			PrimaryOutcome:  relaycommon.ResponseOutcomeRejected,
			RejectionState:  relaycommon.ResponseRejectionAll,
			OutputState:     relaycommon.ResponseOutputEmpty,
			UsageState:      relaycommon.ResponseUsageUpstream,
			StreamState:     relaycommon.ResponseStreamNotStreamed,
			Items: []relaycommon.ResponseSemanticItem{{
				Index:            0,
				PrimaryOutcome:   relaycommon.ResponseOutcomeRejected,
				RejectionState:   relaycommon.ResponseRejectionAll,
				OutputState:      relaycommon.ResponseOutputEmpty,
				ProviderReason:   "content_filter",
				NormalizedReason: "content_filter",
			}},
		},
		Upstream: relaycommon.ResponseEndpointSemantics{Format: types.RelayFormatOpenAI, HTTPStatus: http.StatusOK},
		Client:   relaycommon.ResponseEndpointSemantics{Format: types.RelayFormatOpenAI, HTTPStatus: http.StatusForbidden},
	}
	decision := &relaycommon.ResponseOverrideDecision{
		Configured:           true,
		Evaluated:            true,
		Applied:              true,
		RuleID:               "operation[2]",
		RuleIndex:            2,
		Description:          "Map an upstream business rejection to a client error",
		UpstreamStatusCode:   http.StatusOK,
		ClientStatusCode:     http.StatusForbidden,
		Semantics:            semantics,
		Billable:             true,
		Retryable:            false,
		AffectsChannelHealth: false,
	}
	info := &relaycommon.RelayInfo{
		StartTime:         startTime,
		FirstResponseTime: startTime.Add(250 * time.Millisecond),
		ResponseOverride:  decision,
		ChannelMeta:       &relaycommon.ChannelMeta{},
	}

	other := GenerateTextOtherInfo(ctx, info, 1, 1, 1, 0, 0, 0, 1)

	snapshot := other.Snapshot()
	adminInfo, ok := snapshot["admin_info"].(map[string]interface{})
	require.True(t, ok)
	assert.Same(t, decision, adminInfo["response_override"])
	assert.NotContains(t, snapshot, "response_override")

	encoded, err := common.Marshal(adminInfo["response_override"])
	require.NoError(t, err)
	var audit map[string]interface{}
	require.NoError(t, common.Unmarshal(encoded, &audit))
	assert.Equal(t, true, audit["applied"])
	assert.Equal(t, "operation[2]", audit["rule_id"])
	assert.Equal(t, float64(2), audit["rule_index"])
	assert.Equal(t, "Map an upstream business rejection to a client error", audit["description"])
	assert.Equal(t, float64(http.StatusOK), audit["upstream_status_code"])
	assert.Equal(t, float64(http.StatusForbidden), audit["client_status_code"])
	assert.Equal(t, true, audit["billable"])
	assert.Equal(t, false, audit["retryable"])
	assert.Equal(t, false, audit["affects_channel_health"])

	serializedSemantics, ok := audit["semantics"].(map[string]interface{})
	require.True(t, ok)
	response, ok := serializedSemantics["response"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, relaycommon.ResponseTransportSuccess, response["transport_status"])
	assert.Equal(t, relaycommon.ResponseOutcomeRejected, response["primary_outcome"])
	assert.Equal(t, relaycommon.ResponseRejectionAll, response["rejection_state"])
	assert.Equal(t, relaycommon.ResponseUsageUpstream, response["usage_state"])
	upstream, ok := serializedSemantics["upstream"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, float64(http.StatusOK), upstream["http_status"])
	client, ok := serializedSemantics["client"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, float64(http.StatusForbidden), client["http_status"])
}

func TestAppendStreamStatusIncludesProtocolTerminalAndTransportEnd(t *testing.T) {
	streamStatus := relaycommon.NewStreamStatus()
	streamStatus.SetTerminal("response.failed", "failed")
	streamStatus.SetEndReason(relaycommon.StreamEndReasonHandlerStop, errors.New("mid stream aborted"))
	streamStatus.RecordError("malformed event")
	streamStatus.ObserveToolPayloadBytes(8, 21)
	streamStatus.SetRetryCommitPolicy(relaycommon.StreamRetryCommitPolicyPayload)
	info := &relaycommon.RelayInfo{
		IsStream:              true,
		ReceivedResponseCount: 7,
		StreamStatus:          streamStatus,
	}
	other := model.NewLogOther()

	AppendStreamStatus(info, other)

	streamInfo, ok := other.Snapshot()["stream_status"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "error", streamInfo["status"])
	assert.Equal(t, "streaming", streamInfo["phase"])
	assert.Equal(t, "handler_stop", streamInfo["end_reason"])
	assert.Equal(t, "mid stream aborted", streamInfo["end_error"])
	assert.Equal(t, 7, streamInfo["received_event_count"])
	assert.Equal(t, true, streamInfo["terminal_seen"])
	assert.Equal(t, "response.failed", streamInfo["terminal_event"])
	assert.Equal(t, "failed", streamInfo["terminal_status"])
	assert.Equal(t, "failed", streamInfo["response_status"])
	assert.Equal(t, 1, streamInfo["error_count"])
	assert.Equal(t, []string{"malformed event"}, streamInfo["errors"])
	assert.Equal(t, relaycommon.StreamRetryCommitPolicyPayload, streamInfo["retry_commit_policy"])
	assert.Equal(t, int64(8), streamInfo["partial_tool_name_bytes"])
	assert.Equal(t, int64(21), streamInfo["partial_tool_argument_bytes"])
}

func TestAppendChannelRoutePlanIncludesReasoningHistoryAuditWithoutSensitivePayload(t *testing.T) {
	adminInfo := map[string]interface{}{}
	info := &relaycommon.RelayInfo{
		ChannelRoutePlan: &types.ChannelRoutePlan{RouteMode: types.ChannelRouteModeConverted},
		ReasoningHistory: &relaycommon.ReasoningHistoryAudit{
			PreservedMessages:          2,
			SyntheticClientSignatures:  1,
			OpaqueBlocksSkipped:        3,
			UnsignedLatestTurnWithheld: 4,
			Routes: []relaycommon.ReasoningHistoryRouteAudit{{
				SourceFormat: types.RelayFormatClaude,
				TargetFormat: types.RelayFormatOpenAI,
				ReasonCodes:  []string{relaycommon.ReasoningHistoryReasonPreserved},
			}},
		},
	}

	appendChannelRoutePlan(info, adminInfo)

	protocolRoute, ok := adminInfo["protocol_route"].(map[string]interface{})
	require.True(t, ok)
	reasoningHistory, ok := protocolRoute["reasoning_history"].(*relaycommon.ReasoningHistoryAudit)
	require.True(t, ok)
	assert.Same(t, info.ReasoningHistory, reasoningHistory)
	require.Len(t, reasoningHistory.Routes, 1)
	assert.Equal(t, types.RelayFormat(types.RelayFormatClaude), reasoningHistory.Routes[0].SourceFormat)
	assert.Equal(t, types.RelayFormat(types.RelayFormatOpenAI), reasoningHistory.Routes[0].TargetFormat)
	assert.Equal(t, []string{relaycommon.ReasoningHistoryReasonPreserved}, reasoningHistory.Routes[0].ReasonCodes)
	raw, err := common.Marshal(protocolRoute)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "thinking body")
	assert.NotContains(t, string(raw), "signature value")
}

func TestAppendChannelRoutePlanOmitsReasoningHistoryWithoutEvents(t *testing.T) {
	adminInfo := map[string]interface{}{}
	appendChannelRoutePlan(&relaycommon.RelayInfo{
		ChannelRoutePlan: &types.ChannelRoutePlan{RouteMode: types.ChannelRouteModeConverted},
	}, adminInfo)

	protocolRoute, ok := adminInfo["protocol_route"].(map[string]interface{})
	require.True(t, ok)
	assert.NotContains(t, protocolRoute, "reasoning_history")
}

func TestAppendRelayProtocolInfoIncludesRouteNormalizationAndFinalFormat(t *testing.T) {
	other := model.NewLogOther()
	adminInfo := map[string]interface{}{}
	info := &relaycommon.RelayInfo{
		RelayFormat:             types.RelayFormatClaude,
		RequestConversionChain:  []types.RelayFormat{types.RelayFormatClaude},
		FinalRequestRelayFormat: types.RelayFormatClaude,
		ChannelRoutePlan: &types.ChannelRoutePlan{
			RouteMode:           types.ChannelRouteModeNormalized,
			ClientRelayFormat:   types.RelayFormatClaude,
			UpstreamRelayFormat: types.RelayFormatClaude,
			UpstreamPath:        "/v1/messages",
			RequestNormalizer:   "anthropic_messages_compatible",
			NormalizationOptions: types.RequestNormalizationOptions{
				ReasoningHistoryPolicy: types.ReasoningHistoryPolicyStrip,
			},
			CapabilitySource: "model_override",
		},
		ProtocolNormalization: &types.ProtocolNormalizationAudit{
			Normalizer:                    "anthropic_messages_compatible",
			ReasoningOnlyAssistantDropped: 1,
			EmptyAssistantMessagesDropped: 1,
			ToolIDsNormalized:             2,
		},
	}

	AppendRelayProtocolInfo(info, other, adminInfo)

	protocolRoute, ok := adminInfo["protocol_route"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, types.ChannelRouteModeNormalized, protocolRoute["mode"])
	assert.Equal(t, "anthropic_messages_compatible", protocolRoute["request_normalizer"])
	assert.Equal(t, types.RequestNormalizationOptions{ReasoningHistoryPolicy: types.ReasoningHistoryPolicyStrip}, protocolRoute["normalization_options"])
	assert.Equal(t, "model_override", protocolRoute["capability_source"])
	assert.Same(t, info.ProtocolNormalization, adminInfo["protocol_normalization"])
	snapshot := other.Snapshot()
	assert.Equal(t, []string{"Claude Messages"}, snapshot["request_conversion"])
	assert.Equal(t, types.RelayFormat(types.RelayFormatClaude), snapshot["final_request_relay_format"])
	assert.Equal(t, true, snapshot["claude"])
}

func TestAppendStreamStatusMarksUnexpectedEOFWithoutTerminal(t *testing.T) {
	streamStatus := relaycommon.NewStreamStatus()
	streamStatus.SetEndReason(relaycommon.StreamEndReasonUnexpectedEOF, errors.New("stream ended before terminal event"))
	other := model.NewLogOther()

	AppendStreamStatus(&relaycommon.RelayInfo{IsStream: true, StreamStatus: streamStatus}, other)

	streamInfo, ok := other.Snapshot()["stream_status"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "error", streamInfo["status"])
	assert.Equal(t, "streaming", streamInfo["phase"])
	assert.Equal(t, "unexpected_eof", streamInfo["end_reason"])
	assert.Equal(t, false, streamInfo["terminal_seen"])
	assert.NotContains(t, streamInfo, "terminal_event")
	assert.NotContains(t, streamInfo, "response_status")
}

func TestAppendStreamStatusMarksPreStreamFailure(t *testing.T) {
	other := model.NewLogOther()

	AppendStreamStatus(&relaycommon.RelayInfo{IsStream: true}, other)

	streamInfo, ok := other.Snapshot()["stream_status"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "error", streamInfo["status"])
	assert.Equal(t, "pre_stream", streamInfo["phase"])
	assert.Equal(t, "not_started", streamInfo["end_reason"])
	assert.Equal(t, 0, streamInfo["received_event_count"])
	assert.Equal(t, false, streamInfo["terminal_seen"])
}

func TestGenerateTextOtherInfoPreservesMillisecondTiming(t *testing.T) {
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	start := time.Now().Add(-15800 * time.Millisecond)
	info := &relaycommon.RelayInfo{StartTime: start, FirstResponseTime: start.Add(15350 * time.Millisecond), ChannelMeta: &relaycommon.ChannelMeta{}}
	other := GenerateTextOtherInfo(ctx, info, 1, 1, 1, 0, 0, 0, 1)
	var decoded map[string]any
	require.NoError(t, common.UnmarshalJsonStr(other.JSONString(), &decoded))
	assert.Equal(t, float64(15350), decoded["frt"])
	require.Contains(t, decoded, "use_time_ms")
	assert.GreaterOrEqual(t, decoded["use_time_ms"].(float64), float64(15800))
	assert.LessOrEqual(t, decoded["use_time_ms"].(float64), float64(time.Since(start).Milliseconds()))

	info.StartTime = time.Time{}
	other = GenerateTextOtherInfo(ctx, info, 1, 1, 1, 0, 0, 0, 1)
	assert.NotContains(t, other.Snapshot(), "use_time_ms")
}
