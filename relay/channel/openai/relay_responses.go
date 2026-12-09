package openai

import (
	"fmt"
	"io"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func OaiResponsesHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	// read response body
	var responsesResponse dto.OpenAIResponsesResponse
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}
	err = common.Unmarshal(responseBody, &responsesResponse)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	if oaiError := responsesResponse.GetOpenAIError(); oaiError != nil && oaiError.Type != "" {
		return nil, types.WithOpenAIError(*oaiError, resp.StatusCode)
	}
	info.MergeResponseSemantics(types.RelayFormatOpenAIResponses, responseBody)

	info.ObserveResponseModel(responsesResponse.Model)
	responseBody = rewriteSGLangResponsesCreatedAt(info, responseBody, "created_at", responsesResponse.CreatedAt)

	// 写入新的 response body
	service.IOCopyBytesGracefully(c, resp, responseBody)

	// compute usage
	usage := &dto.Usage{}
	service.ApplyResponsesUsage(usage, responsesResponse.Usage)
	// Count actual tool invocations from Output (not tool declarations).
	for _, output := range responsesResponse.Output {
		switch output.Type {
		case dto.BuildInCallWebSearchCall:
			info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
		case dto.BuildInCallFileSearchCall:
			info.CountBillableToolCall(dto.BuildInCallFileSearchCall, "")
		case dto.BuildInCallFunctionCall:
			info.CountBillableToolCall(dto.BuildInCallFunctionCall, output.Name)
		}
	}
	info.ApplyVendorToolUsage(responseBody)

	imageCounter := &relaycommon.ImageGenerationCallCounter{}
	for i := range responsesResponse.Output {
		imageCounter.Observe(&responsesResponse.Output[i], &i)
	}
	imageCounter.Commit(info)

	return usage, nil
}

func OaiResponsesStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	info.EnablePayloadRetry()
	if resp == nil || resp.Body == nil {
		logger.LogError(c, common.LogText("invalid response or response body"))
		return nil, types.NewError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse)
	}

	defer service.CloseResponseBodyGracefully(resp)

	accumulator := service.NewResponsesUsageAccumulator(info)
	var streamErr *types.NewAPIError

	if rejection := helper.ScanTextStream(c, resp, info, helper.StreamScannerOptions{RequireExplicitTerminal: true}, func(data string, sr *helper.StreamResult) {
		// 每个事件都必须先完成协议解析，避免把损坏的 SSE 继续下发。
		var streamResponse dto.ResponsesStreamResponse
		if err := common.UnmarshalJsonStr(data, &streamResponse); err != nil {
			logger.LogError(c, "failed to unmarshal stream response: "+err.Error())
			streamErr = types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusBadGateway)
			sr.Stop(err)
			return
		}
		if streamResponse.Response != nil {
			data = string(rewriteSGLangResponsesCreatedAt(info, []byte(data), "response.created_at", streamResponse.Response.CreatedAt))
		}
		if err := sendResponsesStreamData(c, streamResponse, data); err != nil {
			streamErr = types.NewOpenAIError(err, types.ErrorCodeBadResponse, http.StatusBadGateway, types.ErrOptionWithSkipRetry())
			sr.Stop(err)
			return
		}
		if info.StreamStatus != nil {
			info.StreamStatus.MarkClientEventCommitted(helper.ObserveStreamDataPayload(data, types.RelayFormatOpenAIResponses).Meaningful)
		}
		accumulator.Observe(&streamResponse, common.StringToByteSlice(data))
		switch streamResponse.Type {
		case "error", "response.error", "response.failed", "response.cancelled":
			if info.StreamStatus != nil {
				info.StreamStatus.TryMarkErrorFrameWritten()
			}
			oaiError := streamResponse.GetOpenAIError()
			if oaiError == nil {
				oaiError = &types.OpenAIError{
					Message: fmt.Sprintf("responses stream ended with %s", streamResponse.Type),
					Type:    "upstream_error",
					Code:    types.ErrorCodeBadResponse,
				}
			}
			options := []types.NewAPIErrorOptions{}
			if !info.BufferResponse {
				options = append(options, types.ErrOptionWithSkipRetry(), types.ErrOptionWithClientErrorWritten())
			}
			streamErr = types.WithOpenAIError(*oaiError, http.StatusBadGateway, options...)
			sr.StopWithTerminal(streamResponse.Type, "failed", streamErr)
		case "response.completed", "response.incomplete", "response.done":
			status := "completed"
			if streamResponse.Type == "response.incomplete" {
				status = "incomplete"
			}
			sr.DoneWithTerminal(streamResponse.Type, status)
		}
	}); rejection != nil {
		return nil, rejection
	}

	usage := accumulator.Finish()
	// The controller owns failed-stream settlement. Preserve the accumulator's
	// usage snapshot so an SSE error can still settle the committed partial work.
	if info.StreamStatus != nil && usage != nil {
		hasUpstreamUsage := usage.PromptTokens > 0 || usage.CompletionTokens > 0 || usage.TotalTokens > 0
		info.StreamStatus.ObservePartialUsage(usage, hasUpstreamUsage, !hasUpstreamUsage)
	}
	if streamErr != nil {
		return nil, streamErr
	}
	if statusErr := helper.StreamStatusError(c, info); statusErr != nil {
		return nil, statusErr
	}

	return usage, nil
}

func rewriteSGLangResponsesCreatedAt(info *relaycommon.RelayInfo, payload []byte, path string, createdAt dto.IntValue) []byte {
	if info.GetChannelType() != constant.ChannelTypeSGLang {
		return payload
	}
	if !gjson.GetBytes(payload, path).Exists() {
		return payload
	}
	patched, err := sjson.SetBytes(payload, path, int(createdAt))
	if err != nil {
		return payload
	}
	return patched
}
