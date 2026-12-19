package common

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	basecommon "github.com/QuantumNous/new-api/common"
	rootdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/relaykit/dto"
)

type StreamEndReason string
type BillingFinalization string
type StreamRetryCommitPolicy string

const (
	StreamEndReasonNone          StreamEndReason = ""
	StreamEndReasonDone          StreamEndReason = "done"
	StreamEndReasonTimeout       StreamEndReason = "timeout"
	StreamEndReasonClientGone    StreamEndReason = "client_gone"
	StreamEndReasonScannerErr    StreamEndReason = "scanner_error"
	StreamEndReasonHandlerStop   StreamEndReason = "handler_stop"
	StreamEndReasonEOF           StreamEndReason = "eof"
	StreamEndReasonUnexpectedEOF StreamEndReason = "unexpected_eof"
	StreamEndReasonPanic         StreamEndReason = "panic"
	StreamEndReasonPingFail      StreamEndReason = "ping_fail"
)

const (
	BillingSettled        BillingFinalization = "settled"
	BillingSettledPartial BillingFinalization = "settled_partial"
	BillingRefunded       BillingFinalization = "refunded"
	BillingFailed         BillingFinalization = "failed"
)

const (
	// StreamRetryCommitPolicyHTTP preserves the legacy rule that any committed HTTP response blocks retries.
	StreamRetryCommitPolicyHTTP StreamRetryCommitPolicy = "http"
	// StreamRetryCommitPolicyPayload allows retries until a meaningful payload or error frame reaches the client.
	StreamRetryCommitPolicyPayload StreamRetryCommitPolicy = "payload"
)

// ResponseOutcome is the protocol-level result of one response, independent of
// how the transport ended. The semantic constants live in response_semantics.go
// and are shared with response override rules.
type ResponseOutcome = string

const maxStreamErrorEntries = 20

var ErrFirstPayloadTimeout = errors.New("timed out waiting for first stream payload")

type StreamErrorEntry struct {
	Message   string
	Timestamp time.Time
}

type StreamStatus struct {
	EndReason StreamEndReason
	EndError  error
	endSet    bool

	mu                       sync.Mutex
	Errors                   []StreamErrorEntry
	ErrorCount               int
	terminalEvent            string
	terminalStatus           string
	appHTTPCommitted         bool
	clientPayloadCommitted   bool
	errorFrameWritten        bool
	candidateErrorFrame      bool
	responseBuffered         bool
	responseBufferingUsed    bool
	clientUnavailable        bool
	streamPolicyVersion      string
	retryCommitPolicy        StreamRetryCommitPolicy
	billingFinalization      BillingFinalization
	billingApplied           bool
	partialUsage             dto.Usage
	hasPartialUsage          bool
	upstreamPromptUsage      bool
	upstreamCompletionUsage  bool
	upstreamInputUsage       bool
	upstreamOutputUsage      bool
	partialUsageEstimated    bool
	firstPayloadAt           time.Time // Candidate output stops the attempt timer.
	clientFirstPayloadAt     time.Time // Real client output, retained across attempts.
	firstPayloadTimer        *time.Timer
	partialToolNameBytes     int64
	partialToolArgumentBytes int64
	response                 ResponseOutcome
	errorCode                string
	errorType                string
	errorStatus              int
	incompleteReason         string
	expectsTerminal          bool
}

// StreamOutcome holds protocol facts used by health classification.
type StreamOutcome struct {
	EndReason        StreamEndReason
	HasErrors        bool
	ExpectsTerminal  bool
	Response         ResponseOutcome
	ErrorCode        string
	ErrorType        string
	ErrorStatus      int
	IncompleteReason string
}

func NewStreamStatus() *StreamStatus {
	return &StreamStatus{response: ResponseOutcomeUnknown}
}

// MarkAppHTTPCommitted records that APP already flushed the downstream status and SSE headers.
func (s *StreamStatus) MarkAppHTTPCommitted() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.appHTTPCommitted = true
	s.mu.Unlock()
}

// AppHTTPIsCommitted reports whether the downstream HTTP response has been committed.
func (s *StreamStatus) AppHTTPIsCommitted() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appHTTPCommitted
}

// MarkClientPayloadCommitted records the first successfully flushed business payload.
func (s *StreamStatus) MarkClientPayloadCommitted() {
	s.MarkClientEventCommitted(true)
}

// MarkClientEventCommitted preserves protocol-specific commit rules independently of the first business output.
func (s *StreamStatus) MarkClientEventCommitted(meaningful bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.responseBuffered {
		s.clientPayloadCommitted = true
		if s.responseBufferingUsed && s.clientFirstPayloadAt.IsZero() {
			s.clientFirstPayloadAt = time.Now()
		}
	}
	if meaningful && s.firstPayloadAt.IsZero() {
		s.firstPayloadAt = time.Now()
		if s.firstPayloadTimer != nil {
			s.firstPayloadTimer.Stop()
			s.firstPayloadTimer = nil
		}
	}
	s.mu.Unlock()
}

// WatchFirstPayload bounds one attempt without cancelling the client.
func (s *StreamStatus) WatchFirstPayload(deadline time.Time, writer *sync.Mutex, cancel func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.firstPayloadAt.IsZero() {
		return
	}
	expire := func() {
		if s.endSet || s.errorFrameWritten || s.candidateErrorFrame {
			return
		}
		s.endSet, s.EndReason, s.EndError = true, StreamEndReasonTimeout, ErrFirstPayloadTimeout
		cancel()
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		expire()
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(remaining, func() {
		// A successful write and its payload mark must win or lose together.
		writer.Lock()
		defer writer.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		// A stopped callback may already be queued when a retry starts.
		if s.firstPayloadTimer == timer {
			expire()
		}
	})
	s.firstPayloadTimer = timer
}

// FinishFirstPayloadWait disarms this attempt and reports its first-payload timeout.
func (s *StreamStatus) FinishFirstPayloadWait() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.firstPayloadTimer != nil {
		s.firstPayloadTimer.Stop()
		s.firstPayloadTimer = nil
	}
	return s.EndError == ErrFirstPayloadTimeout
}

// FirstMeaningfulByteDuration returns the delay from request start to the first flushed payload.
func (s *StreamStatus) FirstMeaningfulByteDuration(start time.Time) time.Duration {
	if s == nil || start.IsZero() {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	firstPayloadAt := s.firstPayloadAt
	if s.responseBufferingUsed {
		firstPayloadAt = s.clientFirstPayloadAt
	}
	if firstPayloadAt.IsZero() || firstPayloadAt.Before(start) {
		return 0
	}
	return firstPayloadAt.Sub(start)
}

// ClientPayloadIsCommitted reports whether a meaningful payload reached the client writer.
func (s *StreamStatus) ClientPayloadIsCommitted() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clientPayloadCommitted
}

// TryMarkErrorFrameWritten atomically reserves the unique downstream error terminal.
func (s *StreamStatus) TryMarkErrorFrameWritten() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.errorFrameWritten || s.responseBuffered && s.candidateErrorFrame {
		return false
	}
	if s.responseBuffered {
		s.candidateErrorFrame = true
	} else {
		s.errorFrameWritten = true
	}
	return true
}

// ErrorFrameIsWritten reports whether an error terminal was already emitted.
func (s *StreamStatus) ErrorFrameIsWritten() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errorFrameWritten || s.responseBuffered && s.candidateErrorFrame
}

// SetResponseBuffered separates staged upstream events from real client commits.
func (s *StreamStatus) SetResponseBuffered(buffered bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.responseBuffered = buffered
	s.responseBufferingUsed = s.responseBufferingUsed || buffered
	s.mu.Unlock()
}

// ResponseBuffered reports whether the current attempt is still staged.
func (s *StreamStatus) ResponseBuffered() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.responseBuffered
}

// SetStreamPolicyVersion records the internal TARGET stream contract version.
func (s *StreamStatus) SetStreamPolicyVersion(version string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.streamPolicyVersion = strings.TrimSpace(version)
	s.mu.Unlock()
}

// StreamPolicyVersion returns the internal TARGET stream contract version.
func (s *StreamStatus) StreamPolicyVersion() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streamPolicyVersion
}

// SetRetryCommitPolicy selects the downstream commit boundary used by transparent retries.
func (s *StreamStatus) SetRetryCommitPolicy(policy StreamRetryCommitPolicy) {
	if s == nil {
		return
	}
	if policy != StreamRetryCommitPolicyPayload {
		policy = StreamRetryCommitPolicyHTTP
	}
	s.mu.Lock()
	s.retryCommitPolicy = policy
	s.mu.Unlock()
}

// RetryCommitPolicy returns the downstream commit boundary used by transparent retries.
func (s *StreamStatus) RetryCommitPolicy() StreamRetryCommitPolicy {
	if s == nil {
		return StreamRetryCommitPolicyHTTP
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retryCommitPolicy == StreamRetryCommitPolicyPayload {
		return StreamRetryCommitPolicyPayload
	}
	return StreamRetryCommitPolicyHTTP
}

// RetryBlocked reports whether a retry could duplicate an already committed downstream response.
func (s *StreamStatus) RetryBlocked(httpCommitted bool) bool {
	if s == nil {
		return httpCommitted
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clientUnavailable {
		return true
	}
	payloadAware := s.retryCommitPolicy == StreamRetryCommitPolicyPayload || s.streamPolicyVersion == "progressive-v1"
	if s.responseBuffered || payloadAware {
		return s.clientPayloadCommitted || s.errorFrameWritten
	}
	return httpCommitted
}

// SetBillingFinalization selects the unique settle/refund outcome.
func (s *StreamStatus) SetBillingFinalization(finalization BillingFinalization) bool {
	if s == nil || finalization == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.billingFinalization != "" {
		return false
	}
	s.billingFinalization = finalization
	return true
}

// MarkBillingFailed 将已选择的结算结果标记为失败，保留副作用只执行一次的状态。
func (s *StreamStatus) MarkBillingFailed() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.billingFinalization == BillingSettled || s.billingFinalization == BillingSettledPartial {
		s.billingFinalization = BillingFailed
	}
}

// GetBillingFinalization returns the selected billing outcome.
func (s *StreamStatus) GetBillingFinalization() BillingFinalization {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.billingFinalization
}

// TryBeginBillingApplication reserves the one financial/logging side effect for this stream.
func (s *StreamStatus) TryBeginBillingApplication() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.billingApplied {
		return false
	}
	s.billingApplied = true
	return true
}

// ObservePartialUsage stores monotonic upstream usage or a local estimate for partial settlement.
func (s *StreamStatus) ObservePartialUsage(rawUsage any, upstream bool, estimated bool) {
	usage := normalizePartialUsage(rawUsage)
	if s == nil || usage == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if upstream {
		previous := s.partialUsage
		dto.MergeUsageNonZero(&s.partialUsage, usage)
		// Keep authoritative totals monotonic, but let the first reported output replace a local estimate.
		s.partialUsage.PromptTokens = max(previous.PromptTokens, s.partialUsage.PromptTokens)
		s.partialUsage.InputTokens = max(previous.InputTokens, s.partialUsage.InputTokens)
		if s.upstreamCompletionUsage {
			s.partialUsage.CompletionTokens = max(previous.CompletionTokens, s.partialUsage.CompletionTokens)
		}
		if s.upstreamOutputUsage {
			s.partialUsage.OutputTokens = max(previous.OutputTokens, s.partialUsage.OutputTokens)
		}
		s.upstreamPromptUsage = s.upstreamPromptUsage || usage.PromptTokens > 0
		s.upstreamCompletionUsage = s.upstreamCompletionUsage || usage.CompletionTokens > 0
		s.upstreamInputUsage = s.upstreamInputUsage || usage.InputTokens > 0
		s.upstreamOutputUsage = s.upstreamOutputUsage || usage.OutputTokens > 0
	} else {
		if !s.upstreamPromptUsage {
			s.partialUsage.PromptTokens = max(s.partialUsage.PromptTokens, usage.PromptTokens)
		}
		if !s.upstreamCompletionUsage {
			s.partialUsage.CompletionTokens = max(s.partialUsage.CompletionTokens, usage.CompletionTokens)
		}
		if !s.upstreamInputUsage {
			s.partialUsage.InputTokens = max(s.partialUsage.InputTokens, usage.InputTokens)
		}
		if !s.upstreamOutputUsage {
			s.partialUsage.OutputTokens = max(s.partialUsage.OutputTokens, usage.OutputTokens)
		}
	}
	s.partialUsage.TotalTokens = max(
		usage.TotalTokens,
		s.partialUsage.PromptTokens+s.partialUsage.CompletionTokens,
		s.partialUsage.InputTokens+s.partialUsage.OutputTokens,
	)
	s.partialUsageEstimated = estimated &&
		(!s.upstreamPromptUsage || !s.upstreamCompletionUsage) &&
		(s.partialUsage.PromptTokens > 0 || s.partialUsage.CompletionTokens > 0)
	s.hasPartialUsage = true
}

// PartialUsageSnapshot returns the current usage, whether it exists, and whether any field is estimated.
func (s *StreamStatus) PartialUsageSnapshot() (dto.Usage, bool, bool) {
	if s == nil {
		return dto.Usage{}, false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	usage := s.partialUsage
	if s.partialUsageEstimated {
		usage.BillingUsage = dto.CloneBillingUsageWithEstimatedCompletion(usage.BillingUsage, usage.CompletionTokens)
	}
	return usage, s.hasPartialUsage, s.partialUsageEstimated
}

func normalizePartialUsage(raw any) *dto.Usage {
	switch usage := raw.(type) {
	case nil:
		return nil
	case *dto.Usage:
		return usage
	case dto.Usage:
		copy := usage
		return &copy
	case *rootdto.Usage:
		if usage == nil {
			return nil
		}
		encoded, err := basecommon.Marshal(*usage)
		if err != nil {
			return nil
		}
		var converted dto.Usage
		if err := basecommon.Unmarshal(encoded, &converted); err != nil {
			return nil
		}
		return &converted
	case rootdto.Usage:
		return normalizePartialUsage(&usage)
	default:
		return nil
	}
}

// ObserveToolPayloadBytes records only tool fragments successfully flushed to the client.
func (s *StreamStatus) ObserveToolPayloadBytes(nameBytes int, argumentBytes int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.partialToolNameBytes += int64(max(0, nameBytes))
	s.partialToolArgumentBytes += int64(max(0, argumentBytes))
	s.mu.Unlock()
}

// ToolPayloadBytes returns flushed tool name and argument bytes for audit logs.
func (s *StreamStatus) ToolPayloadBytes() (int64, int64) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.partialToolNameBytes, s.partialToolArgumentBytes
}

func (s *StreamStatus) SetEndReason(reason StreamEndReason, err error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if reason == StreamEndReasonClientGone || reason == StreamEndReasonPingFail {
		s.clientUnavailable = true
	}
	if s.endSet {
		return
	}
	s.endSet = true
	s.EndReason = reason
	s.EndError = err
}

// ClientUnavailable reports a downstream failure even when an earlier timeout owns the terminal reason.
func (s *StreamStatus) ClientUnavailable() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clientUnavailable
}

// PrepareRetryAttempt clears attempt-local terminal state without replacing the request-level status object.
func (s *StreamStatus) PrepareRetryAttempt() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.clientUnavailable {
		s.endSet = false
		s.EndReason = StreamEndReasonNone
		s.EndError = nil
	}
	if s.firstPayloadTimer != nil {
		s.firstPayloadTimer.Stop()
		s.firstPayloadTimer = nil
	}
	if s.responseBufferingUsed || !s.clientPayloadCommitted {
		s.firstPayloadAt = time.Time{}
	}
	s.candidateErrorFrame = false
	s.partialToolNameBytes, s.partialToolArgumentBytes = 0, 0

	// The failed attempt's usage and terminal errors must not become the next attempt's bill or outcome.
	s.partialUsage = dto.Usage{}
	s.hasPartialUsage, s.partialUsageEstimated = false, false
	s.upstreamPromptUsage, s.upstreamCompletionUsage = false, false
	s.upstreamInputUsage, s.upstreamOutputUsage = false, false
	s.Errors, s.ErrorCount = nil, 0
	s.response, s.incompleteReason = ResponseOutcomeUnknown, ""
	s.errorCode, s.errorType, s.errorStatus = "", "", 0
	s.expectsTerminal = false
	s.terminalEvent = ""
	s.terminalStatus = ""
	s.streamPolicyVersion = ""
	s.retryCommitPolicy = StreamRetryCommitPolicyHTTP
	s.mu.Unlock()
}

// SetTerminal records the protocol-level event that ended the stream.
func (s *StreamStatus) SetTerminal(event string, status string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.terminalEvent = strings.TrimSpace(event)
	s.terminalStatus = strings.TrimSpace(status)
	s.mu.Unlock()
}

// Terminal returns the protocol terminal event and its semantic status.
func (s *StreamStatus) Terminal() (string, string) {
	if s == nil {
		return "", ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.terminalEvent, s.terminalStatus
}

// HasEnded reports whether an end reason has already been selected.
func (s *StreamStatus) HasEnded() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.EndReason != StreamEndReasonNone
}

// End returns the selected stream end reason and error.
func (s *StreamStatus) End() (StreamEndReason, error) {
	if s == nil {
		return StreamEndReasonNone, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.EndReason, s.EndError
}

func (s *StreamStatus) RecordError(msg string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ErrorCount++
	if len(s.Errors) < maxStreamErrorEntries {
		s.Errors = append(s.Errors, StreamErrorEntry{
			Message:   msg,
			Timestamp: time.Now(),
		})
	}
}

// RequireTerminal declares that the protocol always ends with an explicit
// terminal event, so a stream that ends without one was cut short.
func (s *StreamStatus) RequireTerminal() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expectsTerminal = true
}

// MarkCompleted, MarkIncomplete and MarkCancelled keep the first terminal seen;
// MarkFailed always wins because an error after completion is still a failure.
func (s *StreamStatus) MarkCompleted() {
	s.markTerminal(ResponseOutcomeCompleted, "")
}

func (s *StreamStatus) MarkIncomplete(reason string) {
	s.markTerminal(ResponseOutcomeIncomplete, reason)
}

func (s *StreamStatus) MarkCancelled() {
	s.markTerminal(ResponseOutcomeCancelled, "")
}

func (s *StreamStatus) markTerminal(outcome ResponseOutcome, incompleteReason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.response != ResponseOutcomeUnknown {
		return
	}
	s.response = outcome
	s.incompleteReason = incompleteReason
}

// MarkFailed records a protocol failure. Empty details never erase details
// recorded earlier, so a bare error envelope keeps the structured error.
func (s *StreamStatus) MarkFailed(code, errorType string, status int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.response = ResponseOutcomeFailed
	if code != "" {
		s.errorCode = code
	}
	if errorType != "" {
		s.errorType = errorType
	}
	if status != 0 {
		s.errorStatus = status
	}
}

func (s *StreamStatus) ResponseOutcome() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.response == ResponseOutcomeUnknown && s.EndReason == StreamEndReasonNone {
		return ""
	}
	return string(s.response)
}

func (s *StreamStatus) ResponseFailed() bool {
	return s.ResponseOutcome() == string(ResponseOutcomeFailed)
}

func (s *StreamStatus) OutcomeSnapshot() StreamOutcome {
	if s == nil {
		return StreamOutcome{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return StreamOutcome{
		EndReason:        s.EndReason,
		HasErrors:        s.ErrorCount > 0,
		ExpectsTerminal:  s.expectsTerminal,
		Response:         s.response,
		ErrorCode:        s.errorCode,
		ErrorType:        s.errorType,
		ErrorStatus:      s.errorStatus,
		IncompleteReason: s.incompleteReason,
	}
}

func (s *StreamStatus) HasErrors() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ErrorCount > 0
}

func (s *StreamStatus) TotalErrorCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ErrorCount
}

// ErrorMessages returns a stable snapshot of recorded soft stream errors.
func (s *StreamStatus) ErrorMessages() (int, []string) {
	if s == nil {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	messages := make([]string, 0, len(s.Errors))
	for _, entry := range s.Errors {
		messages = append(messages, entry.Message)
	}
	return s.ErrorCount, messages
}

// LogOutcome distinguishes an incomplete model result from a failed transport.
// Native handlers may record only the terminal event or only the response outcome.
func (s *StreamStatus) LogOutcome() ResponseOutcome {
	if s == nil {
		return ResponseOutcomeCompleted
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.normalEnd() || s.EndError != nil || s.ErrorCount != 0 || s.clientUnavailable ||
		s.errorFrameWritten || s.responseBuffered && s.candidateErrorFrame {
		return ResponseOutcomeFailed
	}
	for _, status := range []string{s.response, s.terminalStatus} {
		switch status {
		case ResponseOutcomeFailed, ResponseOutcomeCancelled, ResponseOutcomeRejected:
			return ResponseOutcomeFailed
		}
	}
	if s.response == ResponseOutcomeIncomplete || s.terminalStatus == ResponseOutcomeIncomplete {
		return ResponseOutcomeIncomplete
	}
	if s.expectsTerminal && s.response != ResponseOutcomeCompleted && s.terminalStatus != ResponseOutcomeCompleted {
		return ResponseOutcomeFailed
	}
	return ResponseOutcomeCompleted
}

func (s *StreamStatus) IsNormalEnd() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.normalEnd()
}

func (s *StreamStatus) normalEnd() bool {
	return s.EndReason == StreamEndReasonDone ||
		s.EndReason == StreamEndReasonEOF ||
		s.EndReason == StreamEndReasonHandlerStop
}

func (s *StreamStatus) Summary() string {
	if s == nil {
		return "StreamStatus<nil>"
	}
	b := &strings.Builder{}
	s.mu.Lock()
	defer s.mu.Unlock()
	endError := s.EndError
	fmt.Fprintf(b, "reason=%s", s.EndReason)
	if endError != nil {
		fmt.Fprintf(b, " end_error=%q", endError.Error())
	}
	if s.terminalEvent != "" {
		fmt.Fprintf(b, " terminal_event=%q", s.terminalEvent)
	}
	if s.terminalStatus != "" {
		fmt.Fprintf(b, " terminal_status=%q", s.terminalStatus)
	}
	if s.ErrorCount > 0 {
		fmt.Fprintf(b, " soft_errors=%d", s.ErrorCount)
	}
	return b.String()
}
