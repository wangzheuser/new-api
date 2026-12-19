package controller

import (
	"fmt"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
)

func finalizeResponseOverride(c *gin.Context, relayInfo *relaycommon.RelayInfo) *types.NewAPIError {
	buffer := relaycommon.CurrentResponseOverrideBuffer(c)
	if buffer == nil {
		return nil
	}
	if relayInfo != nil && relayInfo.ResponseOverride != nil && relayInfo.ResponseOverride.Applied {
		buffer.Discard(c)
		return relayInfo.ResponseOverride.ClientError
	}
	if err := buffer.Commit(c); err != nil {
		common.SysError(fmt.Sprintf("failed to commit buffered relay response: %s", err.Error()))
		if buffer.Strict {
			return types.NewError(err, types.ErrorCodeDoRequestFailed, types.ErrOptionWithSkipRetry())
		}
	}
	return nil
}

func relayClientErrorLogContent(err *types.NewAPIError, relayFormat types.RelayFormat) string {
	if err == nil {
		return ""
	}
	message := err.ToOpenAIError().Message
	if relayFormat == types.RelayFormatClaude {
		message = err.ToClaudeError().Message
	}
	if err.StatusCode == 0 {
		return message
	}
	if message == "" {
		return fmt.Sprintf("status_code=%d", err.StatusCode)
	}
	return fmt.Sprintf("status_code=%d, %s", err.StatusCode, message)
}

func recordRelayErrorLog(c *gin.Context, relayInfo *relaycommon.RelayInfo, err *types.NewAPIError, content string, rawError *types.NewAPIError, isIntermediate bool) {
	if err == nil || !constant.ErrorLogEnabled || !types.IsRecordErrorLog(err) {
		return
	}
	if content == "" {
		content = err.MaskSensitiveErrorWithStatusCode()
	}
	channelID := c.GetInt("channel_id")
	if relayInfo != nil && relayInfo.IsContextFallbackActive() {
		channelID = relayInfo.ContextFallback.SourceChannelID
	}
	other := model.NewLogOther()
	other.MergePublic(map[string]any{
		"error_type":   err.GetErrorType(),
		"error_code":   err.GetErrorCode(),
		"status_code":  err.StatusCode,
		"intermediate": isIntermediate,
	})
	service.AppendRequestPath(c, relayInfo, other)
	if !isIntermediate {
		service.AppendFailedStreamStatus(relayInfo, other)
		if limit := service.RequestPolicy(c).AttemptLimit; limit > 0 {
			other.SetAdmin("attempt_limit", limit)
		}
	}
	service.AppendRelayLogAdminInfo(c, relayInfo, other)
	service.AppendResponseModelLogInfo(relayInfo, other)
	service.AppendTaskPluginContextAuditInfo(c, other)
	adminInfo := make(map[string]any)
	if isIntermediate {
		if status, ok := err.GetUpstreamStatusCode(); ok {
			adminInfo["upstream_status_code"] = status
		}
		if relayInfo != nil && relayInfo.UpstreamRequestNotSent {
			adminInfo["upstream_request_not_sent"] = true
		}
		if relayInfo != nil && relayInfo.IsStream && relayInfo.StreamStatus != nil {
			stream := relayInfo.StreamStatus
			switch {
			case stream.ClientUnavailable():
				adminInfo["stream_retry_state"] = "client_unavailable"
			case stream.ErrorFrameIsWritten():
				adminInfo["stream_retry_state"] = "error_frame"
			case stream.ClientPayloadIsCommitted() || relayInfo.ProtocolEventWritten || relayInfo.SendResponseCount > 0:
				adminInfo["stream_retry_state"] = "event_written"
			case relayInfo.InitialStreamRejection != nil:
				adminInfo["stream_retry_state"] = "initial_rejection"
			case relayInfo.ReceivedResponseCount > 0:
				adminInfo["stream_retry_state"] = "upstream_event_seen"
			case stream.AppHTTPIsCommitted():
				adminInfo["stream_retry_state"] = "headers_only"
			default:
				adminInfo["stream_retry_state"] = "no_event"
			}
		}
	}
	service.AppendResponseOverrideAdminInfo(relayInfo, adminInfo)
	service.AppendRelayProtocolInfo(relayInfo, other, adminInfo)
	other.MergeAdmin(adminInfo)
	if relayInfo != nil && relayInfo.GetUpstreamModelName() != "" {
		other.SetPublic("upstream_model_name", relayInfo.GetUpstreamModelName())
	}
	if rawError != nil {
		other.SetPublic("public_error", true)
		if status, ok := rawError.GetUpstreamStatusCode(); ok {
			other.SetAdmin("upstream_status_code", status)
		}
	}
	start := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
	if start.IsZero() {
		start = time.Now()
	}
	model.RecordErrorLog(c, c.GetInt("id"), channelID, c.GetString("original_model"), c.GetString("token_name"), content, c.GetInt("token_id"), int(time.Since(start).Seconds()), common.GetContextKeyBool(c, constant.ContextKeyIsStream), isIntermediate, c.GetString("group"), other.Snapshot())
}
