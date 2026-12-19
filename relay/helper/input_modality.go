package helper

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	rootdto "github.com/QuantumNous/new-api/dto"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const maxInputModalityInspectionDepth = 32

// DetectInputModalities returns the stable set of modalities present in one parsed LLM request.
func DetectInputModalities(request any) []types.InputModality {
	return append([]types.InputModality{types.InputModalityText}, RequiredInputModalities(request)...)
}

// RequiredInputModalities returns only the non-text inputs that constrain routing.
func RequiredInputModalities(request any) []types.InputModality {
	var inputs []types.InputModality
	if requestContainsImage(request) {
		inputs = append(inputs, types.InputModalityImage)
	}
	switch r := request.(type) {
	case *rootdto.ClaudeRequest:
		for _, message := range r.Messages {
			if containsClaudeDocument(message.Content, 0) {
				return append(inputs, types.InputModalityDocument)
			}
		}
	case *kitdto.ClaudeRequest:
		for _, message := range r.Messages {
			if containsClaudeDocument(message.Content, 0) {
				return append(inputs, types.InputModalityDocument)
			}
		}
	}
	return inputs
}

// Only descend through content blocks, never arbitrary tool arguments or metadata.
func containsClaudeDocument(content any, depth int) bool {
	if depth > maxInputModalityInspectionDepth {
		return false
	}
	blocks, _ := content.([]any)
	for _, raw := range blocks {
		block, _ := raw.(map[string]any)
		switch block["type"] {
		case "document":
			return true
		case "tool_result":
			if containsClaudeDocument(block["content"], depth+1) {
				return true
			}
		}
	}
	return false
}

const inputModalityRequestKey = "validated_input_modality_request"

type inputModalityRequest struct {
	format   types.RelayFormat
	request  kitdto.Request
	err      error
	required []types.InputModality
}

// PrepareInputModalityRouting leaves validation errors to the relay handler.
func PrepareInputModalityRouting(c *gin.Context, format types.RelayFormat, modelName string) {
	request, err := GetAndValidateRequest(c, format)
	prepared := inputModalityRequest{format: format, request: request, err: err}
	if err == nil {
		prepared.required = RequiredInputModalities(request)
		if compact, ok := request.(*kitdto.OpenAIResponsesCompactionRequest); ok {
			modelName = compact.Model
		}
		service.GetChannelConstraints(c).SetInputRequirements(modelName, prepared.required...)
	}
	c.Set(inputModalityRequestKey, prepared)
}

// ValidateRequestInputModalities also covers handlers entered without distributor middleware.
func ValidateRequestInputModalities(c *gin.Context, requestedModel string, request any) *types.NewAPIError {
	var required []types.InputModality
	value, _ := c.Get(inputModalityRequestKey)
	if prepared, ok := value.(inputModalityRequest); ok && prepared.request == request {
		required = prepared.required
	} else {
		required = RequiredInputModalities(request)
		service.GetChannelConstraints(c).SetInputRequirements(requestedModel, required...)
	}
	if len(required) == 0 {
		return nil
	}
	channelSettings, _ := common.GetContextKeyType[rootdto.ChannelSettings](c, constant.ContextKeyChannelSetting)
	if !model_setting.InputFilter(requestedModel, required)(channelSettings) {
		return types.UnsupportedInputError(requestedModel, required)
	}
	return nil
}

func requestContainsImage(request any) bool {
	switch value := request.(type) {
	case *rootdto.GeneralOpenAIRequest:
		for _, message := range value.Messages {
			if contentBlocksContainType(message.Content, rootdto.ContentTypeImageURL) {
				return true
			}
		}
	case *rootdto.OpenAIResponsesRequest:
		return rawJSONContainsType(value.Input, "input_image")
	case *rootdto.OpenAIResponsesCompactionRequest:
		return rawJSONContainsType(value.Input, "input_image")
	case *rootdto.ClaudeRequest:
		if anyContainsType(value.System, "image", 0) {
			return true
		}
		for _, message := range value.Messages {
			if anyContainsType(message.Content, "image", 0) {
				return true
			}
		}
	case *rootdto.GeminiChatRequest:
		return geminiRequestContainsImage(value)
	case *kitdto.GeneralOpenAIRequest:
		for _, message := range value.Messages {
			if contentBlocksContainType(message.Content, kitdto.ContentTypeImageURL) {
				return true
			}
		}
	case *kitdto.OpenAIResponsesRequest:
		return rawJSONContainsType(value.Input, "input_image")
	case *kitdto.OpenAIResponsesCompactionRequest:
		return rawJSONContainsType(value.Input, "input_image")
	case *kitdto.ClaudeRequest:
		if anyContainsType(value.System, "image", 0) {
			return true
		}
		for _, message := range value.Messages {
			if anyContainsType(message.Content, "image", 0) {
				return true
			}
		}
	case *kitdto.GeminiChatRequest:
		return geminiRequestContainsImageKit(value)
	}
	return false
}

func geminiRequestContainsImageKit(request *kitdto.GeminiChatRequest) bool {
	if request.SystemInstructions != nil && geminiKitContentContainsImage(*request.SystemInstructions) {
		return true
	}
	for _, content := range request.Contents {
		if geminiKitContentContainsImage(content) {
			return true
		}
	}
	for index := range request.Requests {
		if geminiRequestContainsImageKit(&request.Requests[index]) {
			return true
		}
	}
	return false
}

func geminiKitContentContainsImage(content kitdto.GeminiChatContent) bool {
	for _, part := range content.Parts {
		if (part.InlineData != nil && isImageMIME(part.InlineData.MimeType)) ||
			(part.FileData != nil && isImageMIME(part.FileData.MimeType)) {
			return true
		}
	}
	return false
}

func contentBlocksContainType(value any, target string) bool {
	switch content := value.(type) {
	case map[string]any:
		return content["type"] == target
	case []any:
		for _, block := range content {
			if item, ok := block.(map[string]any); ok && item["type"] == target {
				return true
			}
		}
	}
	return false
}

func isImageMIME(mimeType string) bool {
	return strings.HasPrefix(strings.ToLower(mimeType), "image/")
}

func anyContainsType(value any, target string, depth int) bool {
	if depth > maxInputModalityInspectionDepth {
		return false
	}
	switch item := value.(type) {
	case map[string]any:
		if itemType, ok := item["type"].(string); ok && itemType == target {
			return true
		}
		for _, nested := range item {
			if anyContainsType(nested, target, depth+1) {
				return true
			}
		}
	case []any:
		for _, nested := range item {
			if anyContainsType(nested, target, depth+1) {
				return true
			}
		}
	}
	return false
}

func rawJSONContainsType(raw []byte, target string) bool {
	if len(raw) == 0 || !gjson.ValidBytes(raw) {
		return false
	}
	return gjsonValueContainsType(gjson.ParseBytes(raw), target, 0)
}

func gjsonValueContainsType(value gjson.Result, target string, depth int) bool {
	if depth > maxInputModalityInspectionDepth || (!value.IsObject() && !value.IsArray()) {
		return false
	}
	found := false
	value.ForEach(func(key, nested gjson.Result) bool {
		if value.IsObject() && key.String() == "type" && nested.String() == target {
			found = true
			return false
		}
		if gjsonValueContainsType(nested, target, depth+1) {
			found = true
			return false
		}
		return true
	})
	return found
}

func geminiRequestContainsImage(request *rootdto.GeminiChatRequest) bool {
	if request == nil {
		return false
	}
	if request.SystemInstructions != nil && geminiContentContainsImage(*request.SystemInstructions) {
		return true
	}
	for _, content := range request.Contents {
		if geminiContentContainsImage(content) {
			return true
		}
	}
	for index := range request.Requests {
		if geminiRequestContainsImage(&request.Requests[index]) {
			return true
		}
	}
	return false
}

func geminiContentContainsImage(content rootdto.GeminiChatContent) bool {
	for _, part := range content.Parts {
		if part.InlineData != nil && isImageMIME(part.InlineData.MimeType) {
			return true
		}
		if part.FileData != nil && isImageMIME(part.FileData.MimeType) {
			return true
		}
	}
	return false
}
