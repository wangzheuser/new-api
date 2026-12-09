package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	rootdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/convmeta"
	kitreasoning "github.com/QuantumNous/new-api/relaykit/relayconvert/reasoning"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/model_setting"
	hosttypes "github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/tidwall/gjson"
)

type ThinkingContentInfo struct {
	IsFirstThinkingContent  bool
	SendLastThinkingContent bool
	HasSentThinkingContent  bool
}

const (
	LastMessageTypeNone     = convmeta.LastMessageTypeNone
	LastMessageTypeText     = convmeta.LastMessageTypeText
	LastMessageTypeTools    = convmeta.LastMessageTypeTools
	LastMessageTypeThinking = convmeta.LastMessageTypeThinking
)

// ClaudeConvertInfo now lives with the converters (convmeta); the alias keeps
// host code and adaptors compiling unchanged.
type ClaudeConvertInfo = convmeta.ClaudeConvertInfo

type RerankerInfo struct {
	Documents       []any
	ReturnDocuments bool
}

type BuildInToolInfo struct {
	ToolName          string
	CallCount         int
	SearchContextSize string
	Reported          bool `json:"-"`
}

type ResponsesUsageInfo struct {
	BuiltInTools map[string]*BuildInToolInfo
}

type ChannelMeta struct {
	ChannelType          int
	ChannelId            int
	ChannelName          string
	ChannelIsMultiKey    bool
	ChannelMultiKeyIndex int
	ChannelBaseUrl       string
	ApiType              int
	ApiVersion           string
	ApiKey               string
	Organization         string
	ChannelCreateTime    int64
	ParamOverride        map[string]any
	HeadersOverride      map[string]any
	ChannelSetting       dto.ChannelSettings
	ChannelOtherSettings dto.ChannelOtherSettings
	UpstreamModelName    string
	IsModelMapped        bool
	SupportStreamOptions bool // 是否支持流式选项
}

type TokenCountMeta struct {
	//promptTokens int
	baseEstimatePromptTokens int
	estimatePromptTokens     int
}

// ContextFallbackDecision 保存本次请求的单跳上下文兜底决策，仅用于路由、校验与管理员审计。
type ContextFallbackDecision struct {
	Applied                     bool
	BypassReason                string
	RouteMode                   string
	SourceModel                 string
	FallbackModel               string
	SourceChannelID             int
	TargetChannelID             int
	TargetChannelIDs            []int
	SourceContextWindowTokens   int64
	FallbackContextWindowTokens int64
	ThresholdPercent            int
	ThresholdTokens             int64
	SourceBaseInputTokens       int
	SourcePromptTokens          int
	SourceOutputReserveTokens   int
	SourceDemandTokens          int64
	TargetBaseInputTokens       int
	TargetPromptTokens          int
	TargetOutputReserveTokens   int
	TargetDemandTokens          int64
}

const (
	ReasoningHistoryReasonPreserved                  = "readable_reasoning_preserved"
	ReasoningHistoryReasonBlocksDropped              = "reasoning_history_blocks_dropped"
	ReasoningHistoryReasonReasoningOnlyDropped       = "reasoning_only_assistant_dropped"
	ReasoningHistoryReasonSyntheticClientSignature   = "synthetic_client_signature"
	ReasoningHistoryReasonOpaqueBlockSkipped         = "opaque_block_skipped"
	ReasoningHistoryReasonUnsignedLatestTurnWithheld = "unsigned_latest_tool_turn_withheld"
)

// ReasoningHistoryRouteAudit records one protocol edge and its non-sensitive conversion reasons.
type ReasoningHistoryRouteAudit struct {
	SourceFormat types.RelayFormat `json:"source_format"`
	TargetFormat types.RelayFormat `json:"target_format"`
	ReasonCodes  []string          `json:"reason_codes,omitempty"`
}

// ReasoningHistoryAudit summarizes reasoning-history preservation without storing payload contents.
type ReasoningHistoryAudit struct {
	PreservedMessages            int                          `json:"preserved_messages,omitempty"`
	DroppedReasoningBlocks       int                          `json:"dropped_reasoning_blocks,omitempty"`
	DroppedReasoningOnlyMessages int                          `json:"dropped_reasoning_only_messages,omitempty"`
	SyntheticClientSignatures    int                          `json:"synthetic_client_signatures,omitempty"`
	OpaqueBlocksSkipped          int                          `json:"opaque_blocks_skipped,omitempty"`
	UnsignedLatestTurnWithheld   int                          `json:"unsigned_latest_turn_withheld,omitempty"`
	Routes                       []ReasoningHistoryRouteAudit `json:"routes,omitempty"`
}

type streamLifecycleState struct {
	mu             sync.Mutex
	writeMu        sync.Mutex
	pingerStop     func()
	pingerDone     <-chan struct{}
	upstreamCancel func()
}

var streamLifecycleInitMu sync.Mutex

// ChannelTestHTTP records transport milestones for an administrator's channel test.
type ChannelTestHTTP struct {
	StartedAt  time.Time
	HeadersAt  time.Time
	StatusCode int
}

type RelayInfo struct {
	ContextTruncation        *ContextTruncationState
	HistoryTurnLimit         *HistoryTurnLimitAudit
	CacheUsageSimulation     *CacheUsageState
	CacheUsageSamples        *[2]int
	TokenId                  int
	TokenKey                 string
	TokenGroup               string
	UserId                   int
	UsingGroup               string // 使用的分组，当auto跨分组重试时，会变动
	UserGroup                string // 用户所在分组
	TokenUnlimited           bool
	StartTime                time.Time
	OriginHandlerStartedAt   time.Time
	RequestUploadDuration    time.Duration
	IncomingRequestBodyBytes int64
	FirstResponseTime        time.Time
	FirstPayloadTimeout      time.Duration // Request snapshot, shared by all attempts.
	FirstPayloadDeadline     time.Time     // Deadline of the current upstream attempt.
	isFirstResponse          bool
	//SendLastReasoningResponse bool
	IsStream                 bool
	BufferResponse           bool         // Stage the complete attempt before committing the client response.
	DeferredBilling          func() error // Settlement snapshot for the current candidate only.
	IsGeminiBatchEmbedding   bool
	IsPlayground             bool
	UsePrice                 bool
	RelayMode                int
	RequestedModelName       string // 客户端请求体中的模型，初始化后不再修改
	RoutingModelName         string // 用于渠道选择与计费的内部模型，初始化后不再修改
	AttemptModelName         string // 当前尝试的逻辑模型，可在单跳上下文兜底时切换
	OriginModelName          string
	BillingModelName         string
	ResponseModel            *ResponseModel
	RequestURLPath           string
	RequestHeaders           map[string]string
	ShouldIncludeUsage       bool
	DisablePing              bool // 是否禁止向下游发送自定义 Ping
	ClientWs                 *websocket.Conn
	TargetWs                 *websocket.Conn
	InputAudioFormat         string
	OutputAudioFormat        string
	RealtimeTools            []dto.RealTimeTool
	IsFirstRequest           bool
	AudioUsage               bool
	ReasoningEffort          string
	ReasoningConversion      *dto.ReasoningConversionState
	UserSetting              dto.UserSetting
	UserEmail                string
	UserQuota                int
	RelayFormat              types.RelayFormat
	ChannelRoutePlan         *hosttypes.ChannelRoutePlan
	ClaudeToChatStreamState  any
	ChatToGeminiStreamState  any
	InitialStreamRejection   *types.NewAPIError
	UpstreamRequestNotSent   bool
	TimeoutReplaySafe        *bool // Set after checking an ambiguous timeout against this attempt's wire request.
	ProtocolEventWritten     bool
	ProtocolEndpointRefused  bool
	ProtocolEndpointMismatch bool
	SendResponseCount        int
	ReceivedResponseCount    int
	FinalPreConsumedQuota    int // 最终预消耗的配额
	// ForcePreConsume 为 true 时禁用 BillingSession 的信任额度旁路，
	// 强制预扣全额。用于异步任务（视频/音乐生成等），因为请求返回后任务仍在运行，
	// 必须在提交前锁定全额。
	ForcePreConsume bool
	// Billing 是计费会话，封装了预扣费/结算/退款的统一生命周期。
	// 初始免费组可为 nil；若 auto 重试切换到付费组，会在发送前创建。
	Billing BillingSettler
	// BillingSource indicates whether this request is billed from wallet quota or subscription.
	// "" or "wallet" => wallet; "subscription" => subscription
	BillingSource string
	// BillingSettlementState records whether post-request quota settlement completed.
	BillingSettlementQuota int
	BillingSettlementState string
	// BillingSettlementError keeps a masked diagnostic when settlement needs compensation.
	BillingSettlementError string
	// SubscriptionEntitlementGroup is the group scope selected for subscription billing.
	SubscriptionEntitlementGroup string
	// SubscriptionId is the user_subscriptions.id used when BillingSource == "subscription"
	SubscriptionId int
	// SubscriptionPreConsumed is the amount pre-consumed on subscription item (quota units or 1)
	SubscriptionPreConsumed int64
	// SubscriptionPostDelta is the post-consume delta applied to amount_used (quota units; can be negative).
	SubscriptionPostDelta int64
	// SubscriptionPlanId / SubscriptionPlanTitle are used for logging/UI display.
	SubscriptionPlanId    int
	SubscriptionPlanTitle string
	// RequestId is used for idempotent pre-consume/refund
	RequestId string
	// SubscriptionAmountTotal / SubscriptionAmountUsedAfterPreConsume are used to compute remaining in logs.
	SubscriptionAmountTotal               int64
	SubscriptionAmountUsedAfterPreConsume int64
	IsClaudeBetaQuery                     bool // /v1/messages?beta=true
	IsChannelTest                         bool // channel test request
	ChannelTestHTTP                       *ChannelTestHTTP
	RetryIndex                            int
	LastError                             *types.NewAPIError
	RuntimeHeadersOverride                map[string]any
	UseRuntimeHeadersOverride             bool
	ParamOverrideAudit                    []string
	ReasoningHistory                      *ReasoningHistoryAudit
	ProtocolNormalization                 *types.ProtocolNormalizationAudit
	ResponseSemantics                     ResponseSemantics
	ResponseOverride                      *ResponseOverrideDecision
	ConversationCapture                   *ConversationCapture
	conversionDiagnosticKeys              map[conversionDiagnosticKey]struct{}
	conversionDiagnostics                 []types.ConversionDiagnostic
	conversionDiagnosticsTruncated        bool

	PriceData hosttypes.PriceData

	// QuotaClamp is set (non-nil) when a quota conversion saturated at the
	// supported single-request bound (or NaN fallback) while computing this request's charge.
	// It is surfaced onto the consume/task log's admin_info for auditing.
	QuotaClamp *common.QuotaClamp

	// TieredBillingSnapshot captures tiered billing rules at pre-consume time.
	// Auto-group retries refresh its group-dependent fields before each attempt
	// and again before settlement. Non-nil only when billing mode is "tiered_expr".
	TieredBillingSnapshot *billingexpr.BillingSnapshot
	BillingRequestInput   *billingexpr.RequestInput
	ContextFallback       *ContextFallbackDecision
	BillingImageCount     *int
	ImageRequestCount     int
	ImageQuotaBeforeGroup float64

	Request dto.Request

	// ValidateInputPolicyBody verifies the final serialized request before network I/O.
	ValidateInputPolicyBody func([]byte) error

	// RequestConversionChain records request format conversions in order, e.g.
	// ["openai", "openai_responses"] or ["openai", "claude"].
	RequestConversionChain []types.RelayFormat
	// 最终请求到上游的格式。可由 adaptor 显式设置；
	// 若为空，调用 GetFinalRequestRelayFormat 会回退到 RequestConversionChain 的最后一项或 RelayFormat。
	FinalRequestRelayFormat types.RelayFormat

	StreamStatus                 *StreamStatus
	VendorToolUsage              func(raw []byte) map[string]int
	WebSearchBillingKey          string
	requestInferredToolKey       string
	PerformanceOutputTokens      int64
	PerformanceBusinessRejection bool
	convOptions                  *convmeta.Options
	responsesToolState           *convmeta.ResponsesToolState
	UpstreamRequestBodySize      int64
	streamLifecycle              *streamLifecycleState

	ThinkingContentInfo
	TokenCountMeta
	*ClaudeConvertInfo
	*RerankerInfo
	*ResponsesUsageInfo
	*ChannelMeta
	*TaskRelayInfo
}

// AddDroppedReasoningOnlyMessages records assistant history removed because it had no visible payload.
func (info *RelayInfo) AddDroppedReasoningOnlyMessages(sourceFormat, targetFormat types.RelayFormat, count int) {
	if info == nil || count <= 0 {
		return
	}
	info.AddReasoningHistoryAudit(
		sourceFormat,
		targetFormat,
		ReasoningHistoryReasonReasoningOnlyDropped,
		0, 0, 0, 0,
	)
	info.ReasoningHistory.DroppedReasoningOnlyMessages += count
}

// AddDroppedReasoningBlocks records hidden reasoning blocks removed by a channel compatibility policy.
func (info *RelayInfo) AddDroppedReasoningBlocks(sourceFormat, targetFormat types.RelayFormat, count int) {
	if info == nil || count <= 0 {
		return
	}
	info.AddReasoningHistoryAudit(
		sourceFormat,
		targetFormat,
		ReasoningHistoryReasonBlocksDropped,
		0, 0, 0, 0,
	)
	info.ReasoningHistory.DroppedReasoningBlocks += count
}

// AddReasoningHistoryAudit adds a payload-free reasoning conversion event to the request audit.
func (info *RelayInfo) AddReasoningHistoryAudit(sourceFormat, targetFormat types.RelayFormat, reasonCode string,
	preservedMessages, syntheticClientSignatures, opaqueBlocksSkipped, unsignedLatestTurnWithheld int,
) {
	if info == nil {
		return
	}
	if info.ReasoningHistory == nil {
		info.ReasoningHistory = &ReasoningHistoryAudit{}
	}
	audit := info.ReasoningHistory
	audit.PreservedMessages += preservedMessages
	audit.SyntheticClientSignatures += syntheticClientSignatures
	audit.OpaqueBlocksSkipped += opaqueBlocksSkipped
	audit.UnsignedLatestTurnWithheld += unsignedLatestTurnWithheld

	for i := range audit.Routes {
		route := &audit.Routes[i]
		if route.SourceFormat != sourceFormat || route.TargetFormat != targetFormat {
			continue
		}
		for _, existing := range route.ReasonCodes {
			if existing == reasonCode {
				return
			}
		}
		route.ReasonCodes = append(route.ReasonCodes, reasonCode)
		return
	}
	audit.Routes = append(audit.Routes, ReasoningHistoryRouteAudit{
		SourceFormat: sourceFormat,
		TargetFormat: targetFormat,
		ReasonCodes:  []string{reasonCode},
	})
}

// HasReasoningHistoryAudit reports whether any reasoning conversion event was recorded.
func (info *RelayInfo) HasReasoningHistoryAudit() bool {
	if info == nil || info.ReasoningHistory == nil {
		return false
	}
	audit := info.ReasoningHistory
	return audit.PreservedMessages > 0 || audit.DroppedReasoningBlocks > 0 || audit.DroppedReasoningOnlyMessages > 0 || audit.SyntheticClientSignatures > 0 ||
		audit.OpaqueBlocksSkipped > 0 || audit.UnsignedLatestTurnWithheld > 0
}

func (info *RelayInfo) getStreamLifecycle() *streamLifecycleState {
	if info == nil {
		return nil
	}
	streamLifecycleInitMu.Lock()
	if info.streamLifecycle == nil {
		info.streamLifecycle = &streamLifecycleState{}
	}
	state := info.streamLifecycle
	streamLifecycleInitMu.Unlock()
	return state
}

// StreamWriterMutex returns the shared lock used by APP Ping and business SSE frames.
func (info *RelayInfo) StreamWriterMutex() *sync.Mutex {
	state := info.getStreamLifecycle()
	if state == nil {
		return nil
	}
	return &state.writeMu
}

// SetStreamUpstreamCancel binds cancellation of the active TARGET request to the stream lifecycle.
func (info *RelayInfo) SetStreamUpstreamCancel(cancel func()) {
	state := info.getStreamLifecycle()
	if state == nil {
		return
	}
	state.mu.Lock()
	previous := state.upstreamCancel
	state.upstreamCancel = cancel
	state.mu.Unlock()
	if previous != nil {
		previous()
	}
}

// CancelStreamUpstream cancels the active TARGET request exactly once.
func (info *RelayInfo) CancelStreamUpstream() {
	state := info.getStreamLifecycle()
	if state == nil {
		return
	}
	state.mu.Lock()
	cancel := state.upstreamCancel
	state.upstreamCancel = nil
	state.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// SetStreamPinger binds the request-level pinger to the complete upstream relay lifecycle.
func (info *RelayInfo) SetStreamPinger(stop func(), done <-chan struct{}) {
	state := info.getStreamLifecycle()
	if state == nil {
		return
	}
	state.mu.Lock()
	previousStop := state.pingerStop
	previousDone := state.pingerDone
	state.pingerStop = stop
	state.pingerDone = done
	state.mu.Unlock()
	if previousStop != nil {
		previousStop()
		if previousDone != nil {
			<-previousDone
		}
	}
}

// HasStreamPinger reports whether a request-level pinger is active.
func (info *RelayInfo) HasStreamPinger() bool {
	state := info.getStreamLifecycle()
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.pingerStop != nil
}

// StopStreamPinger stops and joins the request-level pinger exactly once.
func (info *RelayInfo) StopStreamPinger() {
	state := info.getStreamLifecycle()
	if state == nil {
		return
	}
	state.mu.Lock()
	stop := state.pingerStop
	done := state.pingerDone
	state.pingerStop = nil
	state.pingerDone = nil
	state.mu.Unlock()
	if stop != nil {
		stop()
	}
	info.CancelStreamUpstream()
	if done != nil {
		<-done
	}
}

func (info *RelayInfo) InitChannelMeta(c *gin.Context) {
	info.resetAttemptState(c)
	channelType := common.GetContextKeyInt(c, constant.ContextKeyChannelType)
	paramOverride := common.GetContextKeyStringMap(c, constant.ContextKeyChannelParamOverride)
	headerOverride := common.GetContextKeyStringMap(c, constant.ContextKeyChannelHeaderOverride)
	attemptModelName := common.GetContextKeyString(c, constant.ContextKeyAttemptModel)
	if attemptModelName == "" {
		attemptModelName = info.GetAttemptModelName()
	}
	apiType, _ := common.ChannelType2APIType(channelType)
	channelMeta := &ChannelMeta{
		ChannelType:          channelType,
		ChannelId:            common.GetContextKeyInt(c, constant.ContextKeyChannelId),
		ChannelName:          common.GetContextKeyString(c, constant.ContextKeyChannelName),
		ChannelIsMultiKey:    common.GetContextKeyBool(c, constant.ContextKeyChannelIsMultiKey),
		ChannelMultiKeyIndex: common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex),
		ChannelBaseUrl:       common.GetContextKeyString(c, constant.ContextKeyChannelBaseUrl),
		ApiType:              apiType,
		ApiVersion:           c.GetString("api_version"),
		ApiKey:               common.GetContextKeyString(c, constant.ContextKeyChannelKey),
		Organization:         c.GetString("channel_organization"),
		ChannelCreateTime:    c.GetInt64("channel_create_time"),
		ParamOverride:        paramOverride,
		HeadersOverride:      headerOverride,
		UpstreamModelName:    attemptModelName,
		IsModelMapped:        false,
		SupportStreamOptions: false,
	}

	if channelType == constant.ChannelTypeAzure {
		channelMeta.ApiVersion = GetAPIVersion(c)
	}
	if channelType == constant.ChannelTypeVertexAi {
		channelMeta.ApiVersion = c.GetString("region")
	}
	if routePlan, ok := common.GetContextKeyType[hosttypes.ChannelRoutePlan](c, constant.ContextKeyChannelRoutePlan); ok {
		info.ChannelRoutePlan = &routePlan
	}

	channelSetting, ok := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting)
	if !ok {
		if rootSetting, rootOK := common.GetContextKeyType[rootdto.ChannelSettings](c, constant.ContextKeyChannelSetting); rootOK {
			if encoded, marshalErr := common.Marshal(rootSetting); marshalErr == nil {
				ok = common.Unmarshal(encoded, &channelSetting) == nil
			}
		}
	}
	if ok {
		channelMeta.ChannelSetting = channelSetting
	}
	channelOtherSettings, ok := common.GetContextKeyType[dto.ChannelOtherSettings](c, constant.ContextKeyChannelOtherSetting)
	if !ok {
		if rootSettings, rootOK := common.GetContextKeyType[rootdto.ChannelOtherSettings](c, constant.ContextKeyChannelOtherSetting); rootOK {
			if encoded, marshalErr := common.Marshal(rootSettings); marshalErr == nil {
				ok = common.Unmarshal(encoded, &channelOtherSettings) == nil
			}
		}
	}
	if ok {
		channelMeta.ChannelOtherSettings = channelOtherSettings
	}

	if channelType == constant.ChannelTypeAdvancedCustom &&
		!channelMeta.ChannelSetting.PassThroughBodyEnabled &&
		c.Request != nil && c.Request.URL != nil {
		route, matched := channelMeta.ChannelOtherSettings.AdvancedCustom.MatchPathForModel(c.Request.URL.Path, info.OriginModelName)
		if matched && route.PassThroughBodyEnabled {
			channelMeta.ChannelSetting.PassThroughBodyEnabled = true
		}
	}

	if streamSupportedChannels[channelMeta.ChannelType] {
		channelMeta.SupportStreamOptions = true
	}

	info.ChannelMeta = channelMeta
	info.InitInputPolicyState()
	StartConversationCapture(c, info)
	StartResponseOverrideBuffer(c, info)
	ApplyFinalResponseWriter(c)

	// Channel identity feeds the converter options snapshot (e.g.
	// OpenRouterDialect); drop the cache so a cross-channel retry rebuilds it.
	info.convOptions = nil
	// The adaptor Init of this attempt sets the vendor billing hooks again.
	info.VendorToolUsage = nil
	info.WebSearchBillingKey = ""
	if info.requestInferredToolKey != "" && info.ResponsesUsageInfo != nil {
		delete(info.ResponsesUsageInfo.BuiltInTools, info.requestInferredToolKey)
	}
	info.requestInferredToolKey = ""
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled || channelMeta.ChannelSetting.PassThroughBodyEnabled {
		info.ReasoningEffort = ""
		info.ReasoningConversion = nil
	} else {
		info.ReasoningEffort = reasoningEffortFromRequest(info.Request)
		info.ReasoningConversion = nil
	}

	// reset some fields based on channel meta
	// 重置某些字段，例如模型名称等
	info.OriginModelName = info.GetAttemptModelName()
	info.ResetEstimatePromptTokens()
	if info.Request != nil {
		info.Request.SetModelName(info.GetRequestedModelName())
	}
}

// resetAttemptState clears response and billing facts produced by the previous relay attempt.
func (info *RelayInfo) resetAttemptState(c *gin.Context) {
	info.ReceivedResponseCount, info.SendResponseCount = 0, 0
	info.InitialStreamRejection = nil
	info.UpstreamRequestNotSent = false
	info.TimeoutReplaySafe = nil
	info.ProtocolEventWritten = false
	info.DeferredBilling = nil
	if info.BufferResponse && (info.StreamStatus == nil || !info.StreamStatus.ClientPayloadIsCommitted()) {
		info.FirstResponseTime = info.StartTime.Add(-time.Second)
		info.isFirstResponse = true
	}
	info.ProtocolEndpointMismatch = false
	info.FinalRequestRelayFormat = ""
	info.RequestConversionChain = nil
	info.InitRequestConversionChain()
	// Prompt diagnostics describe only this attempt, including retries that bypass injection.
	common.SetContextKey(c, constant.ContextKeySystemPromptApplied, false)
	common.SetContextKey(c, constant.ContextKeySystemPromptOverride, false)
	common.SetContextKey(c, constant.ContextKeySystemPromptTokens, 0)
	for _, key := range []constant.ContextKey{
		constant.ContextKeySystemPromptSource, constant.ContextKeySystemPromptModel,
		constant.ContextKeySystemPromptBypassReason,
	} {
		common.SetContextKey(c, key, "")
	}
	// Response model declarations belong to one channel attempt only.
	info.ResponseModel = nil
	if (info.IsStream || info.BufferResponse) && info.StreamStatus != nil && !info.StreamStatus.ClientPayloadIsCommitted() &&
		(info.BufferResponse || !info.StreamStatus.ErrorFrameIsWritten()) {
		// Clear attempt-local terminal state; the request-level pinger, status object, and writer lock remain stable.
		info.StreamStatus.PrepareRetryAttempt()
	}
	common.SetContextKey(c, constant.ContextKeyLocalCountTokens, false)
	common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "")
	c.Set("claude_web_search_requests", 0)
	c.Set("image_generation_call", false)
	c.Set("image_generation_call_quality", "")
	c.Set("image_generation_call_size", "")

	if info.ResponsesUsageInfo == nil {
		return
	}
	for _, tool := range info.ResponsesUsageInfo.BuiltInTools {
		if tool != nil && (info.BufferResponse || !tool.Reported) {
			tool.CallCount = 0
			tool.Reported = false
		}
	}
}

func (info *RelayInfo) ToString() string {
	if info == nil {
		return "RelayInfo<nil>"
	}

	// Basic info
	b := &strings.Builder{}
	fmt.Fprintf(b, "RelayInfo{ ")
	fmt.Fprintf(b, "RelayFormat: %s, ", info.RelayFormat)
	fmt.Fprintf(b, "RelayMode: %d, ", info.RelayMode)
	fmt.Fprintf(b, "IsStream: %t, ", info.IsStream)
	fmt.Fprintf(b, "IsPlayground: %t, ", info.IsPlayground)
	fmt.Fprintf(b, "RequestURLPath: %q, ", info.RequestURLPath)
	fmt.Fprintf(b, "RequestedModelName: %q, ", info.RequestedModelName)
	fmt.Fprintf(b, "RoutingModelName: %q, ", info.RoutingModelName)
	fmt.Fprintf(b, "AttemptModelName: %q, ", info.AttemptModelName)
	fmt.Fprintf(b, "OriginModelName: %q, ", info.OriginModelName)
	if info.BillingModelName != "" && info.BillingModelName != info.OriginModelName {
		fmt.Fprintf(b, "BillingModelName: %q, ", info.BillingModelName)
	}
	fmt.Fprintf(b, "EstimatePromptTokens: %d, ", info.estimatePromptTokens)
	fmt.Fprintf(b, "ShouldIncludeUsage: %t, ", info.ShouldIncludeUsage)
	fmt.Fprintf(b, "DisablePing: %t, ", info.DisablePing)
	fmt.Fprintf(b, "SendResponseCount: %d, ", info.SendResponseCount)
	fmt.Fprintf(b, "FinalPreConsumedQuota: %d, ", info.FinalPreConsumedQuota)

	// User & token info (mask secrets)
	fmt.Fprintf(b, "User{ Id: %d, Email: %q, Group: %q, UsingGroup: %q, Quota: %d }, ",
		info.UserId, common.MaskEmail(info.UserEmail), info.UserGroup, info.UsingGroup, info.UserQuota)
	fmt.Fprintf(b, "Token{ Id: %d, Unlimited: %t, Key: ***masked*** }, ", info.TokenId, info.TokenUnlimited)

	// Time info
	latencyMs := info.FirstResponseTime.Sub(info.StartTime).Milliseconds()
	fmt.Fprintf(b, "Timing{ Start: %s, FirstResponse: %s, LatencyMs: %d }, ",
		info.StartTime.Format(time.RFC3339Nano), info.FirstResponseTime.Format(time.RFC3339Nano), latencyMs)

	// Audio / realtime
	if info.InputAudioFormat != "" || info.OutputAudioFormat != "" || len(info.RealtimeTools) > 0 || info.AudioUsage {
		fmt.Fprintf(b, "Realtime{ AudioUsage: %t, InFmt: %q, OutFmt: %q, Tools: %d }, ",
			info.AudioUsage, info.InputAudioFormat, info.OutputAudioFormat, len(info.RealtimeTools))
	}

	// Reasoning
	if info.ReasoningEffort != "" {
		fmt.Fprintf(b, "ReasoningEffort: %q, ", info.ReasoningEffort)
	}

	// Price data (non-sensitive)
	if info.PriceData.UsePrice {
		fmt.Fprintf(b, "PriceData{ %s }, ", info.PriceData.ToSetting())
	}

	// Channel metadata (mask ApiKey)
	if info.ChannelMeta != nil {
		cm := info.ChannelMeta
		fmt.Fprintf(b, "ChannelMeta{ Type: %d, Id: %d, IsMultiKey: %t, MultiKeyIndex: %d, BaseURL: %q, ApiType: %d, ApiVersion: %q, Organization: %q, CreateTime: %d, UpstreamModelName: %q, IsModelMapped: %t, SupportStreamOptions: %t, ApiKey: ***masked*** }, ",
			cm.ChannelType, cm.ChannelId, cm.ChannelIsMultiKey, cm.ChannelMultiKeyIndex, cm.ChannelBaseUrl, cm.ApiType, cm.ApiVersion, cm.Organization, cm.ChannelCreateTime, cm.UpstreamModelName, cm.IsModelMapped, cm.SupportStreamOptions)
	}

	// Responses usage info (non-sensitive)
	if info.ResponsesUsageInfo != nil && len(info.ResponsesUsageInfo.BuiltInTools) > 0 {
		fmt.Fprintf(b, "ResponsesTools{ ")
		first := true
		for name, tool := range info.ResponsesUsageInfo.BuiltInTools {
			if !first {
				fmt.Fprintf(b, ", ")
			}
			first = false
			if tool != nil {
				fmt.Fprintf(b, "%s: calls=%d", name, tool.CallCount)
			} else {
				fmt.Fprintf(b, "%s: calls=0", name)
			}
		}
		fmt.Fprintf(b, " }, ")
	}

	fmt.Fprintf(b, "}")
	return b.String()
}

// 定义支持流式选项的通道类型
var streamSupportedChannels = map[int]bool{
	constant.ChannelTypeOpenAI:         true,
	constant.ChannelTypeAnthropic:      true,
	constant.ChannelTypeAws:            true,
	constant.ChannelTypeGemini:         true,
	constant.ChannelCloudflare:         true,
	constant.ChannelTypeAzure:          true,
	constant.ChannelTypeVolcEngine:     true,
	constant.ChannelTypeOllama:         true,
	constant.ChannelTypeXai:            true,
	constant.ChannelTypeDeepSeek:       true,
	constant.ChannelTypeBaiduV2:        true,
	constant.ChannelTypeZhipu_v4:       true,
	constant.ChannelTypeAli:            true,
	constant.ChannelTypeSubmodel:       true,
	constant.ChannelTypeCodex:          true,
	constant.ChannelTypeMoonshot:       true,
	constant.ChannelTypeMiniMax:        true,
	constant.ChannelTypeSiliconFlow:    true,
	constant.ChannelTypeAdvancedCustom: true,
	constant.ChannelTypeSub2API:        true,
	constant.ChannelTypeNewAPI:         true,
	constant.ChannelTypeVLLM:           true,
	constant.ChannelTypeSGLang:         true,
	constant.ChannelTypeTencent:        true,
}

func GenRelayInfoWs(c *gin.Context, ws *websocket.Conn) *RelayInfo {
	info := genBaseRelayInfo(c, nil)
	info.RelayFormat = types.RelayFormatOpenAIRealtime
	info.ClientWs = ws
	info.InputAudioFormat = "pcm16"
	info.OutputAudioFormat = "pcm16"
	info.IsFirstRequest = true
	return info
}

func GenRelayInfoClaude(c *gin.Context, request dto.Request) *RelayInfo {
	info := genBaseRelayInfo(c, request)
	info.RelayFormat = types.RelayFormatClaude
	info.ShouldIncludeUsage = false
	info.ClaudeConvertInfo = &ClaudeConvertInfo{
		LastMessagesType: LastMessageTypeNone,
	}
	info.IsClaudeBetaQuery = c.Query("beta") == "true"
	return info
}

func GenRelayInfoRerank(c *gin.Context, request *dto.RerankRequest) *RelayInfo {
	info := genBaseRelayInfo(c, request)
	info.RelayMode = relayconstant.RelayModeRerank
	info.RelayFormat = types.RelayFormatRerank
	info.RerankerInfo = &RerankerInfo{
		Documents:       request.Documents,
		ReturnDocuments: request.GetReturnDocuments(),
	}
	return info
}

func GenRelayInfoOpenAIAudio(c *gin.Context, request dto.Request) *RelayInfo {
	info := genBaseRelayInfo(c, request)
	info.RelayFormat = types.RelayFormatOpenAIAudio
	return info
}

func GenRelayInfoEmbedding(c *gin.Context, request dto.Request) *RelayInfo {
	info := genBaseRelayInfo(c, request)
	info.RelayFormat = types.RelayFormatEmbedding
	return info
}

func GenRelayInfoResponses(c *gin.Context, request *dto.OpenAIResponsesRequest) *RelayInfo {
	info := genBaseRelayInfo(c, request)
	info.RelayMode = relayconstant.RelayModeResponses
	info.RelayFormat = types.RelayFormatOpenAIResponses

	info.ResponsesUsageInfo = &ResponsesUsageInfo{
		BuiltInTools: make(map[string]*BuildInToolInfo),
	}
	if len(request.Tools) > 0 {
		for _, tool := range request.GetToolsMap() {
			toolType := common.Interface2String(tool["type"])
			info.ResponsesUsageInfo.BuiltInTools[toolType] = &BuildInToolInfo{
				ToolName:  toolType,
				CallCount: 0,
			}
		}
	}
	return info
}

func GenRelayInfoGemini(c *gin.Context, request dto.Request) *RelayInfo {
	info := genBaseRelayInfo(c, request)
	info.RelayFormat = types.RelayFormatGemini
	info.ShouldIncludeUsage = false

	return info
}

func GenRelayInfoImage(c *gin.Context, request dto.Request) *RelayInfo {
	info := genBaseRelayInfo(c, request)
	info.RelayFormat = types.RelayFormatOpenAIImage
	return info
}

func GenRelayInfoOpenAI(c *gin.Context, request dto.Request) *RelayInfo {
	info := genBaseRelayInfo(c, request)
	info.RelayFormat = types.RelayFormatOpenAI
	return info
}

func reasoningEffortFromRequest(request dto.Request) string {
	var effort string
	switch req := request.(type) {
	case *dto.GeneralOpenAIRequest:
		if req == nil {
			return ""
		}
		effort = req.ReasoningEffort
		if strings.TrimSpace(effort) == "" && len(req.Reasoning) > 0 {
			value := gjson.GetBytes(req.Reasoning, "effort")
			if value.Type == gjson.String {
				effort = value.String()
			}
		}
	case *dto.OpenAIResponsesRequest:
		if req != nil && req.Reasoning != nil {
			effort = req.Reasoning.Effort
		}
	case *dto.ClaudeRequest:
		if req != nil {
			effort = req.GetEfforts()
		}
	case *dto.GeminiChatRequest:
		if req != nil && req.GenerationConfig.ThinkingConfig != nil {
			config := req.GenerationConfig.ThinkingConfig
			effort = config.ThinkingLevel
			if canonical, err := kitreasoning.ParseEffort(effort); err == nil {
				effort = string(canonical)
			}
			if effort == "" && config.ThinkingBudget != nil {
				effort = string(kitreasoning.EffortFromBudget(*config.ThinkingBudget))
			}
		}
	}
	return strings.TrimSpace(effort)
}

func genBaseRelayInfo(c *gin.Context, request dto.Request) *RelayInfo {

	//channelType := common.GetContextKeyInt(c, constant.ContextKeyChannelType)
	//channelId := common.GetContextKeyInt(c, constant.ContextKeyChannelId)
	//paramOverride := common.GetContextKeyStringMap(c, constant.ContextKeyChannelParamOverride)

	tokenGroup := common.GetContextKeyString(c, constant.ContextKeyTokenGroup)
	// 当令牌分组为空时，表示使用用户分组
	if tokenGroup == "" {
		tokenGroup = common.GetContextKeyString(c, constant.ContextKeyUserGroup)
	}

	startTime := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
	if startTime.IsZero() {
		startTime = time.Now()
	}

	isStream := false

	if request != nil {
		isStream = request.IsStream(c.Request)
	}
	c.Set(string(constant.ContextKeyIsStream), isStream)

	// firstResponseTime = time.Now() - 1 second

	reqId := common.GetContextKeyString(c, common.RequestIdKey)
	if reqId == "" {
		reqId = common.NewRequestId()
	}
	reasoningEffort := reasoningEffortFromRequest(request)
	info := &RelayInfo{
		Request:         request,
		ReasoningEffort: reasoningEffort,

		RequestId:  reqId,
		UserId:     common.GetContextKeyInt(c, constant.ContextKeyUserId),
		UsingGroup: common.GetContextKeyString(c, constant.ContextKeyUsingGroup),
		UserGroup:  common.GetContextKeyString(c, constant.ContextKeyUserGroup),
		UserQuota:  common.GetContextKeyInt(c, constant.ContextKeyUserQuota),
		UserEmail:  common.GetContextKeyString(c, constant.ContextKeyUserEmail),

		RequestedModelName: common.GetContextKeyString(c, constant.ContextKeyOriginalModel),
		RoutingModelName:   common.GetContextKeyString(c, constant.ContextKeyOriginalModel),
		AttemptModelName:   common.GetContextKeyString(c, constant.ContextKeyOriginalModel),
		OriginModelName:    common.GetContextKeyString(c, constant.ContextKeyOriginalModel),

		TokenId:        common.GetContextKeyInt(c, constant.ContextKeyTokenId),
		TokenKey:       common.GetContextKeyString(c, constant.ContextKeyTokenKey),
		TokenUnlimited: common.GetContextKeyBool(c, constant.ContextKeyTokenUnlimited),
		TokenGroup:     tokenGroup,

		isFirstResponse: true,
		RelayMode:       relayconstant.Path2RelayMode(c.Request.URL.Path),
		RequestURLPath:  c.Request.URL.String(),
		RequestHeaders:  cloneRequestHeaders(c),
		IsStream:        isStream,

		StartTime:         startTime,
		FirstResponseTime: startTime.Add(-time.Second),
		ThinkingContentInfo: ThinkingContentInfo{
			IsFirstThinkingContent:  true,
			SendLastThinkingContent: false,
		},
		TokenCountMeta: TokenCountMeta{
			//promptTokens: common.GetContextKeyInt(c, constant.ContextKeyPromptTokens),
			estimatePromptTokens: common.GetContextKeyInt(c, constant.ContextKeyEstimatedTokens),
		},
	}

	if info.RelayMode == relayconstant.RelayModeUnknown {
		info.RelayMode = c.GetInt("relay_mode")
	}

	if strings.HasPrefix(c.Request.URL.Path, "/pg") {
		info.IsPlayground = true
		info.RequestURLPath = strings.TrimPrefix(info.RequestURLPath, "/pg")
		info.RequestURLPath = "/v1" + info.RequestURLPath
	}

	userSetting, ok := common.GetContextKeyType[dto.UserSetting](c, constant.ContextKeyUserSetting)
	if ok {
		info.UserSetting = userSetting
	}

	return info
}

func cloneRequestHeaders(c *gin.Context) map[string]string {
	if c == nil || c.Request == nil {
		return nil
	}
	if len(c.Request.Header) == 0 {
		return nil
	}
	headers := make(map[string]string, len(c.Request.Header))
	for key := range c.Request.Header {
		value := strings.TrimSpace(c.Request.Header.Get(key))
		if value == "" {
			continue
		}
		headers[key] = value
	}
	if len(headers) == 0 {
		return nil
	}
	return headers
}

func GenRelayInfo(c *gin.Context, relayFormat types.RelayFormat, request dto.Request, ws *websocket.Conn) (*RelayInfo, error) {
	var info *RelayInfo
	var err error
	switch relayFormat {
	case types.RelayFormatOpenAI:
		info = GenRelayInfoOpenAI(c, request)
	case types.RelayFormatOpenAIAudio:
		info = GenRelayInfoOpenAIAudio(c, request)
	case types.RelayFormatOpenAIImage:
		info = GenRelayInfoImage(c, request)
	case types.RelayFormatOpenAIRealtime:
		info = GenRelayInfoWs(c, ws)
	case types.RelayFormatClaude:
		info = GenRelayInfoClaude(c, request)
	case types.RelayFormatRerank:
		if request, ok := request.(*dto.RerankRequest); ok {
			info = GenRelayInfoRerank(c, request)
			break
		}
		err = errors.New("request is not a RerankRequest")
	case types.RelayFormatGemini:
		info = GenRelayInfoGemini(c, request)
	case types.RelayFormatEmbedding:
		info = GenRelayInfoEmbedding(c, request)
	case types.RelayFormatOpenAIResponses:
		if request, ok := request.(*dto.OpenAIResponsesRequest); ok {
			info = GenRelayInfoResponses(c, request)
			break
		}
		// Root-module DTOs share the request contract but have a distinct Go
		// type; normalize them through JSON at this module boundary.
		encoded, marshalErr := common.Marshal(request)
		if marshalErr == nil {
			converted := &dto.OpenAIResponsesRequest{}
			if unmarshalErr := common.Unmarshal(encoded, converted); unmarshalErr == nil {
				info = GenRelayInfoResponses(c, converted)
				break
			}
		}
		err = errors.New("request is not a OpenAIResponsesRequest")
	case types.RelayFormatOpenAIResponsesCompaction:
		if request, ok := request.(*dto.OpenAIResponsesCompactionRequest); ok {
			return GenRelayInfoResponsesCompaction(c, request), nil
		}
		return nil, errors.New("request is not a OpenAIResponsesCompactionRequest")
	case types.RelayFormatOpenAIAlphaSearch:
		if request, ok := request.(*dto.AlphaSearchRequest); ok {
			return GenRelayInfoAlphaSearch(c, request), nil
		}
		return nil, errors.New("request is not a AlphaSearchRequest")
	case types.RelayFormatTask:
		info = genBaseRelayInfo(c, nil)
		info.TaskRelayInfo = &TaskRelayInfo{}
	case types.RelayFormatMjProxy:
		info = genBaseRelayInfo(c, nil)
		info.TaskRelayInfo = &TaskRelayInfo{}
	default:
		err = errors.New("invalid relay format")
	}

	if err != nil {
		return nil, err
	}
	if info == nil {
		return nil, errors.New("failed to build relay info")
	}

	info.InitRequestConversionChain()
	return info, nil
}

func (info *RelayInfo) InitRequestConversionChain() {
	if info == nil {
		return
	}
	if len(info.RequestConversionChain) > 0 {
		return
	}
	if info.RelayFormat == "" {
		return
	}
	info.RequestConversionChain = []types.RelayFormat{info.RelayFormat}
}

func (info *RelayInfo) AppendRequestConversion(format types.RelayFormat) {
	if info == nil {
		return
	}
	if format == "" {
		return
	}
	if len(info.RequestConversionChain) == 0 {
		info.RequestConversionChain = []types.RelayFormat{format}
		return
	}
	last := info.RequestConversionChain[len(info.RequestConversionChain)-1]
	if last == format {
		return
	}
	info.RequestConversionChain = append(info.RequestConversionChain, format)
}

func (info *RelayInfo) GetFinalRequestRelayFormat() types.RelayFormat {
	if info == nil {
		return ""
	}
	if info.FinalRequestRelayFormat != "" {
		return info.FinalRequestRelayFormat
	}
	if n := len(info.RequestConversionChain); n > 0 {
		return info.RequestConversionChain[n-1]
	}
	return info.RelayFormat
}

// AcceptStreamPolicyVersion limits progressive settlement and retry semantics to native Chat/Claude streams.
func (info *RelayInfo) AcceptStreamPolicyVersion(version string) string {
	version = strings.TrimSpace(version)
	if info == nil || !info.IsStream || version != "progressive-v1" {
		return ""
	}
	finalFormat := info.GetFinalRequestRelayFormat()
	if info.RelayFormat != finalFormat {
		return ""
	}
	if finalFormat != types.RelayFormatOpenAI && finalFormat != types.RelayFormatClaude {
		return ""
	}
	return version
}

// ResolveStreamRetryCommitPolicy returns the local retry boundary for the selected protocol route.
func (info *RelayInfo) ResolveStreamRetryCommitPolicy() StreamRetryCommitPolicy {
	if info == nil || !info.IsStream || info.ChannelRoutePlan == nil {
		return StreamRetryCommitPolicyHTTP
	}
	// Planned text routes write every downstream business event through StreamStatus-aware helpers.
	switch info.ChannelRoutePlan.RouteMode {
	case hosttypes.ChannelRouteModeNative, hosttypes.ChannelRouteModeNormalized, hosttypes.ChannelRouteModeConverted:
		return StreamRetryCommitPolicyPayload
	default:
		return StreamRetryCommitPolicyHTTP
	}
}

// TracksFirstPayload reports whether this text route marks flushed downstream business events.
func (info *RelayInfo) TracksFirstPayload() bool {
	if info == nil || !info.IsStream || info.FirstPayloadDeadline.IsZero() || info.ChannelMeta == nil {
		return false
	}
	switch info.RelayFormat {
	case types.RelayFormatClaude, types.RelayFormatOpenAIResponses:
	case types.RelayFormatOpenAI:
		if request, ok := info.Request.(*dto.GeneralOpenAIRequest); ok && (len(request.Audio) != 0 || len(request.Modalities) != 0) {
			// The text commit marker doesn't cover audio or other multimodal output.
			return false
		}
	default:
		return false
	}
	if info.ResolveStreamRetryCommitPolicy() == StreamRetryCommitPolicyPayload {
		return true
	}
	// Legacy conversions that buffer or rewrite another endpoint need their own flush instrumentation.
	if info.ApiType != constant.APITypeAnthropic && info.ApiType != constant.APITypeOpenAI {
		return false
	}
	switch info.RelayFormat {
	case types.RelayFormatClaude:
		return info.ApiType == constant.APITypeAnthropic && info.RelayMode != relayconstant.RelayModeResponses
	case types.RelayFormatOpenAI:
		return info.RelayMode == relayconstant.RelayModeChatCompletions
	default:
		return info.RelayMode == relayconstant.RelayModeResponses
	}
}

// EnablePayloadRetry marks a shared stream handler as payload-aware.
func (info *RelayInfo) EnablePayloadRetry() {
	if info == nil || !info.IsStream {
		return
	}
	if info.StreamStatus == nil {
		info.StreamStatus = NewStreamStatus()
	}
	info.StreamStatus.SetRetryCommitPolicy(StreamRetryCommitPolicyPayload)
}

func GenRelayInfoResponsesCompaction(c *gin.Context, raw any) *RelayInfo {
	request, ok := raw.(*dto.OpenAIResponsesCompactionRequest)
	if !ok {
		data, err := common.Marshal(raw)
		if err != nil {
			return nil
		}
		request = &dto.OpenAIResponsesCompactionRequest{}
		if common.Unmarshal(data, request) != nil {
			return nil
		}
	}
	info := genBaseRelayInfo(c, request)
	info.RequestedModelName = request.Model
	if info.RelayMode == relayconstant.RelayModeUnknown {
		info.RelayMode = relayconstant.RelayModeResponsesCompact
	}
	info.RelayFormat = types.RelayFormatOpenAIResponsesCompaction
	return info
}

func GenRelayInfoAlphaSearch(c *gin.Context, request *dto.AlphaSearchRequest) *RelayInfo {
	info := genBaseRelayInfo(c, request)
	if info.RelayMode == relayconstant.RelayModeUnknown {
		info.RelayMode = relayconstant.RelayModeAlphaSearch
	}
	info.RelayFormat = types.RelayFormatOpenAIAlphaSearch
	info.ResponsesUsageInfo = &ResponsesUsageInfo{
		BuiltInTools: map[string]*BuildInToolInfo{
			dto.BuildInToolWebSearchPreview: {
				ToolName:  dto.BuildInToolWebSearchPreview,
				CallCount: 0,
			},
		},
	}
	return info
}

//func (info *RelayInfo) SetPromptTokens(promptTokens int) {
//	info.promptTokens = promptTokens
//}

// SetEstimatePromptTokens 保存客户端原始请求的 token 估算基线。
func (info *RelayInfo) SetEstimatePromptTokens(promptTokens int) {
	info.baseEstimatePromptTokens = promptTokens
	info.estimatePromptTokens = promptTokens
}

// SetInjectedPromptTokenDelta 使用初始估算加上当前渠道实际注入的 token 增量，避免重试时重复累加。
func (info *RelayInfo) SetInjectedPromptTokenDelta(delta int) {
	info.estimatePromptTokens = info.baseEstimatePromptTokens + delta
}

// ResetEstimatePromptTokens 在切换渠道时恢复客户端原始请求的 token 估算。
func (info *RelayInfo) ResetEstimatePromptTokens() {
	info.estimatePromptTokens = info.baseEstimatePromptTokens
}

// GetEstimatePromptTokens 返回当前渠道实际请求使用的 token 估算。
func (info *RelayInfo) GetEstimatePromptTokens() int {
	if info == nil {
		return 0
	}
	return info.estimatePromptTokens
}

// GetRequestedModelName 返回初始化后保持不变的客户端请求模型。
func (info *RelayInfo) GetRequestedModelName() string {
	if info == nil {
		return ""
	}
	if info.RequestedModelName != "" {
		return info.RequestedModelName
	}
	if info.RoutingModelName != "" {
		return info.RoutingModelName
	}
	return info.OriginModelName
}

// GetRoutingModelName 返回初始化后保持不变的渠道选择与计费模型。
func (info *RelayInfo) GetRoutingModelName() string {
	if info == nil {
		return ""
	}
	if info.RoutingModelName != "" {
		return info.RoutingModelName
	}
	if info.OriginModelName != "" {
		return info.OriginModelName
	}
	return info.RequestedModelName
}

// GetBillingModelName 返回 fallback 发生前已冻结的初始计费模型。
func (info *RelayInfo) GetBillingModelName() string {
	if info == nil {
		return ""
	}
	if info.BillingModelName != "" {
		return info.BillingModelName
	}
	return info.GetRoutingModelName()
}

func (info *RelayInfo) GetOriginModelName() string {
	if info == nil {
		return ""
	}
	return info.OriginModelName
}

func (info *RelayInfo) GetUpstreamModelName() string {
	if info == nil || info.ChannelMeta == nil {
		return ""
	}
	return info.UpstreamModelName
}

func (info *RelayInfo) HasChannelMeta() bool { return info != nil && info.ChannelMeta != nil }
func (info *RelayInfo) GetChannelID() int {
	if info == nil || info.ChannelMeta == nil {
		return 0
	}
	return info.ChannelId
}
func (info *RelayInfo) GetChannelType() int {
	if info == nil || info.ChannelMeta == nil {
		return 0
	}
	return info.ChannelType
}
func (info *RelayInfo) GetIsStream() bool { return info != nil && info.IsStream }
func (info *RelayInfo) GetReasoningEffort() string {
	if info == nil {
		return ""
	}
	return info.ReasoningEffort
}
func (info *RelayInfo) SetReasoningEffort(effort string) {
	if info != nil {
		info.ReasoningEffort = strings.TrimSpace(effort)
	}
}
func (info *RelayInfo) ReasoningState() *dto.ReasoningConversionState {
	if info == nil {
		return nil
	}
	return info.ReasoningConversion
}
func (info *RelayInfo) EnsureClaudeConvertInfo() *convmeta.ClaudeConvertInfo {
	if info == nil {
		return &convmeta.ClaudeConvertInfo{LastMessagesType: convmeta.LastMessageTypeNone}
	}
	if info.ClaudeConvertInfo == nil {
		info.ClaudeConvertInfo = &convmeta.ClaudeConvertInfo{LastMessagesType: convmeta.LastMessageTypeNone}
	}
	return info.ClaudeConvertInfo
}
func (info *RelayInfo) ResponsesToolState() *convmeta.ResponsesToolState {
	if info == nil {
		return nil
	}
	return info.responsesToolState
}
func (info *RelayInfo) SetResponsesToolState(state *convmeta.ResponsesToolState) {
	if info != nil {
		info.responsesToolState = state
	}
}
func (info *RelayInfo) GetSendResponseCount() int {
	if info == nil {
		return 0
	}
	return info.SendResponseCount
}
func (info *RelayInfo) IncrSendResponseCount() {
	if info != nil {
		info.SendResponseCount++
	}
}

// ConvOptions returns a request-scoped snapshot used by relaykit converters.
func (info *RelayInfo) ConvOptions() *convmeta.Options {
	if info != nil && info.convOptions != nil {
		return info.convOptions
	}
	claudeSettings := model_setting.GetClaudeSettings()
	geminiSettings := model_setting.GetGeminiSettings()
	options := &convmeta.Options{
		Claude: convmeta.ClaudeOptions{
			ThinkingAdapterEnabled:                claudeSettings.ThinkingAdapterEnabled,
			ThinkingAdapterBudgetTokensPercentage: claudeSettings.ThinkingAdapterBudgetTokensPercentage,
			DefaultMaxTokens:                      claudeSettings.GetDefaultMaxTokens,
		},
		Gemini: convmeta.GeminiOptions{
			ThinkingAdapterEnabled:                geminiSettings.ThinkingAdapterEnabled,
			ThinkingAdapterBudgetTokensPercentage: geminiSettings.ThinkingAdapterBudgetTokensPercentage,
			FunctionCallThoughtSignatureEnabled:   geminiSettings.FunctionCallThoughtSignatureEnabled,
			SupportsImagine:                       model_setting.IsGeminiModelSupportImagine,
			SafetySetting:                         model_setting.GetGeminiSafetySetting,
		},
		OpenRouterDialect:      info != nil && info.GetChannelType() == constant.ChannelTypeOpenRouter,
		PreserveThinkingSuffix: model_setting.ShouldPreserveThinkingSuffix,
		PreserveEffortTail:     model_setting.ShouldPreserveEffortTail,
	}
	if info != nil {
		if info.ChannelMeta != nil {
			options.ToolLossPolicy = types.ConversionLossPolicy(info.ChannelOtherSettings.ToolLossPolicy)
		}
		info.convOptions = options
	}
	return options
}

func (info *RelayInfo) UpdateImageCount(count int64) {
	if info == nil || count <= 0 || count > int64(dto.MaxImageN) {
		return
	}
	if info.PriceData.UsePrice {
		info.PriceData.AddOtherRatio("n", float64(count))
	}
	if info.BillingImageCount != nil || info.TieredBillingSnapshot != nil {
		n := int(count)
		info.BillingImageCount = &n
	}
}

func (info *RelayInfo) RequestedImageCount() int {
	if info == nil {
		return 1
	}
	if info.ImageRequestCount > 0 {
		return info.ImageRequestCount
	}
	if request, ok := info.Request.(*dto.ImageRequest); ok && request != nil {
		if n, err := request.ImageCount(false); err == nil && n > 0 {
			return n
		}
	}
	if info.TieredBillingSnapshot != nil && info.TieredBillingSnapshot.EstimatedImageCount != nil && *info.TieredBillingSnapshot.EstimatedImageCount > 0 {
		return *info.TieredBillingSnapshot.EstimatedImageCount
	}
	return 1
}

// GetAttemptModelName 返回当前渠道尝试应使用的逻辑模型。
func (info *RelayInfo) GetAttemptModelName() string {
	if info == nil {
		return ""
	}
	if info.AttemptModelName != "" {
		return info.AttemptModelName
	}
	return info.GetRoutingModelName()
}

// SetAttemptModelName 切换当前尝试模型，不改动初始计费模型。
func (info *RelayInfo) SetAttemptModelName(modelName string) {
	if info == nil || modelName == "" {
		return
	}
	info.AttemptModelName = modelName
}

// IsContextFallbackActive 返回本次请求是否已锁定上下文兜底。
func (info *RelayInfo) IsContextFallbackActive() bool {
	return info != nil && info.ContextFallback != nil && info.ContextFallback.Applied
}

func (info *RelayInfo) SetFirstResponseTime() {
	if info.isFirstResponse {
		info.FirstResponseTime = time.Now()
		info.isFirstResponse = false
	}
}

func (info *RelayInfo) HasSendResponse() bool {
	return info.FirstResponseTime.After(info.StartTime)
}

type OriginTaskRef struct {
	TaskID         string
	UpstreamTaskID string
	Action         string
	Status         string
	Data           []byte
}

type TaskRelayInfo struct {
	Action       string
	OriginTaskID string
	// PublicTaskID 是提交时预生成的 task_xxxx 格式公开 ID，
	// 供 DoResponse 在返回给客户端时使用（避免暴露上游真实 ID）。
	PublicTaskID string

	ConsumeQuota bool

	// OriginTasks are plugin-declared public-task dependencies resolved by the
	// host. Driver hooks receive these as ctx.originTasks; presenters do not.
	OriginTasks []OriginTaskRef

	// LockedChannel holds the full channel object when the request is bound to
	// a specific channel (e.g., remix on origin task's channel). Stored as any
	// to avoid an import cycle with model; callers type-assert to *model.Channel.
	LockedChannel any
}

type TaskSubmitReq struct {
	Prompt         string         `json:"prompt"`
	Model          string         `json:"model,omitempty"`
	Mode           string         `json:"mode,omitempty"`
	Image          string         `json:"image,omitempty"`
	Images         []string       `json:"images,omitempty"`
	Size           string         `json:"size,omitempty"`
	Duration       int            `json:"duration,omitempty"`
	Seconds        string         `json:"seconds,omitempty"`
	InputReference string         `json:"input_reference,omitempty"`
	Metadata       map[string]any `json:"metadata,omitempty"`
}

func (t *TaskSubmitReq) GetPrompt() string {
	return t.Prompt
}

func (t *TaskSubmitReq) HasImage() bool {
	return len(t.Images) > 0
}

func (t *TaskSubmitReq) UnmarshalJSON(data []byte) error {
	type Alias TaskSubmitReq
	aux := &struct {
		Metadata json.RawMessage `json:"metadata,omitempty"`
		Duration json.RawMessage `json:"duration,omitempty"`
		*Alias
	}{
		Alias: (*Alias)(t),
	}

	if err := common.Unmarshal(data, &aux); err != nil {
		return err
	}

	if len(aux.Duration) > 0 {
		var durationInt int
		if err := common.Unmarshal(aux.Duration, &durationInt); err == nil {
			t.Duration = durationInt
		} else {
			var durationStr string
			if err := common.Unmarshal(aux.Duration, &durationStr); err == nil && durationStr != "" {
				if v, err := strconv.Atoi(durationStr); err == nil {
					t.Duration = v
				}
			}
		}
	}

	if len(aux.Metadata) > 0 {
		var metadataStr string
		if err := common.Unmarshal(aux.Metadata, &metadataStr); err == nil && metadataStr != "" {
			var metadataObj map[string]any
			if err := common.Unmarshal([]byte(metadataStr), &metadataObj); err == nil {
				t.Metadata = metadataObj
				return nil
			}
		}

		var metadataObj map[string]any
		if err := common.Unmarshal(aux.Metadata, &metadataObj); err == nil {
			t.Metadata = metadataObj
		}
	}

	return nil
}
func (t *TaskSubmitReq) UnmarshalMetadata(v any) error {
	metadata := t.Metadata
	if metadata != nil {
		metadataBytes, err := common.Marshal(metadata)
		if err != nil {
			return fmt.Errorf("marshal metadata failed: %w", err)
		}
		err = common.Unmarshal(metadataBytes, v)
		if err != nil {
			return fmt.Errorf("unmarshal metadata to target failed: %w", err)
		}
	}
	return nil
}

type TaskInfo struct {
	Code             int             `json:"code"`
	TaskID           string          `json:"task_id"`
	Status           string          `json:"status"`
	Reason           string          `json:"reason,omitempty"`
	Url              string          `json:"url,omitempty"`
	RemoteUrl        string          `json:"remote_url,omitempty"`
	Progress         string          `json:"progress,omitempty"`
	CompletionTokens int             `json:"completion_tokens,omitempty"` // 用于按倍率计费
	TotalTokens      int             `json:"total_tokens,omitempty"`      // 用于按倍率计费
	UsageFacts       map[string]any  `json:"usage_facts,omitempty"`
	PluginState      json.RawMessage `json:"plugin_state,omitempty"`
}

func FailTaskInfo(reason string) *TaskInfo {
	return &TaskInfo{
		Status: "FAILURE",
		Reason: reason,
	}
}

// RemoveDisabledFields 从请求 JSON 数据中移除渠道设置中禁用的字段
// service_tier: 服务层级字段，可能导致额外计费（OpenAI、Claude、Responses API 支持）
// inference_geo: Claude 数据驻留推理区域字段（仅 Claude 支持，默认过滤）
// speed: Claude 推理速度模式字段（仅 Claude 支持，默认过滤）
// store: 数据存储授权字段，涉及用户隐私（仅 OpenAI、Responses API 支持，默认允许透传，禁用后可能导致 Codex 无法使用）
// safety_identifier: 安全标识符，用于向 OpenAI 报告违规用户（仅 OpenAI 支持，涉及用户隐私）
// stream_options.include_obfuscation: 响应流混淆控制字段（仅 OpenAI Responses API 支持）
func RemoveDisabledFields(jsonData []byte, channelOtherSettings dto.ChannelOtherSettings, channelPassThroughEnabled bool) ([]byte, error) {
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled || channelPassThroughEnabled {
		return jsonData, nil
	}
	if !hasRemovableDisabledField(jsonData, channelOtherSettings) {
		return jsonData, nil
	}

	var data map[string]any
	if err := common.Unmarshal(jsonData, &data); err != nil {
		common.SysError(common.LogText("RemoveDisabledFields Unmarshal error :%s", err.Error()))
		return jsonData, nil
	}

	// 默认移除 service_tier，除非明确允许（避免额外计费风险）
	if !channelOtherSettings.AllowServiceTier {
		if _, exists := data["service_tier"]; exists {
			delete(data, "service_tier")
		}
	}

	// 默认移除 inference_geo，除非明确允许（避免在未授权情况下透传数据驻留区域）
	if !channelOtherSettings.AllowInferenceGeo {
		if _, exists := data["inference_geo"]; exists {
			delete(data, "inference_geo")
		}
	}

	// 默认移除 speed，除非明确允许（避免意外切换 Claude 推理速度模式）
	if !channelOtherSettings.AllowSpeed {
		if _, exists := data["speed"]; exists {
			delete(data, "speed")
		}
	}

	// 默认允许 store 透传，除非明确禁用（禁用可能影响 Codex 使用）
	if channelOtherSettings.DisableStore {
		if _, exists := data["store"]; exists {
			delete(data, "store")
		}
	}

	// 默认移除 safety_identifier，除非明确允许（保护用户隐私，避免向 OpenAI 报告用户信息）
	if !channelOtherSettings.AllowSafetyIdentifier {
		if _, exists := data["safety_identifier"]; exists {
			delete(data, "safety_identifier")
		}
	}

	// 默认移除 stream_options.include_obfuscation，除非明确允许（避免关闭响应流混淆保护）
	if !channelOtherSettings.AllowIncludeObfuscation {
		if streamOptionsAny, exists := data["stream_options"]; exists {
			if streamOptions, ok := streamOptionsAny.(map[string]any); ok {
				if _, includeExists := streamOptions["include_obfuscation"]; includeExists {
					delete(streamOptions, "include_obfuscation")
				}
				if len(streamOptions) == 0 {
					delete(data, "stream_options")
				} else {
					data["stream_options"] = streamOptions
				}
			}
		}
	}

	jsonDataAfter, err := common.Marshal(data)
	if err != nil {
		common.SysError(common.LogText("RemoveDisabledFields Marshal error :%s", err.Error()))
		return jsonData, nil
	}
	return jsonDataAfter, nil
}

func hasRemovableDisabledField(jsonData []byte, channelOtherSettings dto.ChannelOtherSettings) bool {
	values := gjson.GetManyBytes(
		jsonData,
		"service_tier",
		"inference_geo",
		"speed",
		"store",
		"safety_identifier",
		"stream_options.include_obfuscation",
	)

	return (!channelOtherSettings.AllowServiceTier && values[0].Exists()) ||
		(!channelOtherSettings.AllowInferenceGeo && values[1].Exists()) ||
		(!channelOtherSettings.AllowSpeed && values[2].Exists()) ||
		(channelOtherSettings.DisableStore && values[3].Exists()) ||
		(!channelOtherSettings.AllowSafetyIdentifier && values[4].Exists()) ||
		(!channelOtherSettings.AllowIncludeObfuscation && values[5].Exists())
}

// RemoveGeminiDisabledFields removes disabled fields from Gemini request JSON data
// Currently supports removing functionResponse.id field which Vertex AI does not support
func RemoveGeminiDisabledFields(jsonData []byte) ([]byte, error) {
	if !model_setting.GetGeminiSettings().RemoveFunctionResponseIdEnabled {
		return jsonData, nil
	}

	var data map[string]any
	if err := common.Unmarshal(jsonData, &data); err != nil {
		common.SysError(common.LogText("RemoveGeminiDisabledFields Unmarshal error: %s", err.Error()))
		return jsonData, nil
	}

	// Process contents array
	// Handle both camelCase (functionResponse) and snake_case (function_response)
	if contents, ok := data["contents"].([]any); ok {
		for _, content := range contents {
			if contentMap, ok := content.(map[string]any); ok {
				if parts, ok := contentMap["parts"].([]any); ok {
					for _, part := range parts {
						if partMap, ok := part.(map[string]any); ok {
							// Check functionResponse (camelCase)
							if funcResp, ok := partMap["functionResponse"].(map[string]any); ok {
								delete(funcResp, "id")
							}
							// Check function_response (snake_case)
							if funcResp, ok := partMap["function_response"].(map[string]any); ok {
								delete(funcResp, "id")
							}
						}
					}
				}
			}
		}
	}

	jsonDataAfter, err := common.Marshal(data)
	if err != nil {
		common.SysError(common.LogText("RemoveGeminiDisabledFields Marshal error: %s", err.Error()))
		return jsonData, nil
	}
	return jsonDataAfter, nil
}
