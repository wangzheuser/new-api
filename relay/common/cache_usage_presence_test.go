package common

import (
	"github.com/QuantumNous/new-api/types"
	"github.com/stretchr/testify/assert"
	"testing"
)

// TestCachePresenceRawFacts verifies native JSON and terminal SSE usage before zero-filling converters.
func TestCachePresenceRawFacts(t *testing.T) {
	for _, tc := range []struct {
		name         string
		format       types.RelayFormat
		bodies       []string
		state        string
		input, cache bool
	}{
		{"chat absent", types.RelayFormatOpenAI, []string{`{"usage":{"prompt_tokens":100}}`}, "absent", true, false},
		{"chat zero", types.RelayFormatOpenAI, []string{`{"usage":{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":0}}}`}, "present", true, false},
		{"chat read after zero", types.RelayFormatOpenAI, []string{
			`{"usage":{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":0}}}`,
			`{"usage":{"prompt_tokens_details":{"cached_tokens":40}}}`,
			`{"usage":{"prompt_tokens_details":{"cached_tokens":0}}}`,
		}, "present", true, true},
		{"chat input write alias", types.RelayFormatOpenAI, []string{`{"usage":{"prompt_tokens":100,"input_tokens_details":{"cache_write_tokens":40}}}`}, "present", true, true},
		{"chat cache modality", types.RelayFormatOpenAI, []string{`{"usage":{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens_details":{"text_tokens":40}}}}`}, "present", true, true},
		{"responses terminal zero", types.RelayFormatOpenAIResponses, []string{`{"type":"response.completed","response":{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":0}}}}`}, "present", true, false},
		{"responses write", types.RelayFormatOpenAIResponses, []string{`{"response":{"usage":{"input_tokens":100,"input_tokens_details":{"cache_write_tokens":40}}}}`}, "present", true, true},
		{"responses lifetime creation", types.RelayFormatOpenAIResponses, []string{`{"usage":{"input_tokens":100,"input_tokens_details":{"cache_write_tokens_details":{"ttl_12h_tokens":40}}}}`}, "present", true, true},
		{"responses zero details", types.RelayFormatOpenAIResponses, []string{`{"usage":{"input_tokens":100,"input_tokens_details":{"cache_write_tokens_details":{"ttl_30m_tokens":0,"ttl_12h_tokens":0},"cached_tokens_details":{"text_tokens":0,"image_tokens":0,"audio_tokens":0}}}}`}, "present", true, false},
		{"responses invalid detail", types.RelayFormatOpenAIResponses, []string{`{"usage":{"input_tokens":100,"input_tokens_details":{"cache_write_tokens_details":{"ttl_12h_tokens":-1}}}}`}, "invalid", true, false},
		{"claude start", types.RelayFormatClaude, []string{`{"type":"message_start","message":{"usage":{"input_tokens":100}}}`}, "absent", true, false},
		{"claude zero", types.RelayFormatClaude, []string{`{"usage":{"input_tokens":100,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0}}}`}, "present", true, false},
		{"claude lifetime creation", types.RelayFormatClaude, []string{`{"usage":{"input_tokens":100,"cache_creation":{"ephemeral_1h_input_tokens":40}}}`}, "present", true, true},
		{"claude invalid then zero", types.RelayFormatClaude, []string{
			`{"usage":{"input_tokens":100,"cache_creation_input_tokens":null}}`,
			`{"usage":{"cache_creation_input_tokens":0}}`,
		}, "invalid", true, false},
		{"gemini zero", types.RelayFormatGemini, []string{`{"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":0}}`}, "present", true, false},
		{"gemini read", types.RelayFormatGemini, []string{`{"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":40}}`}, "present", true, true},
		{"invalid input", types.RelayFormatOpenAI, []string{`{"usage":{"prompt_tokens":1.5}}`}, "invalid", false, false},
		{"negative cache", types.RelayFormatOpenAI, []string{`{"usage":{"prompt_tokens":100,"cached_tokens":-1}}`}, "invalid", true, false},
		{"oversized cache", types.RelayFormatOpenAI, []string{`{"usage":{"prompt_tokens":100,"cached_tokens":2147483648}}`}, "invalid", true, false},
		{"no usage", types.RelayFormatOpenAI, []string{`{"choices":[]}`}, "unknown", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &RelayInfo{CacheUsageSimulation: &CacheUsageState{Presence: "unknown"}}
			for _, body := range tc.bodies {
				info.ObserveCacheUsage(tc.format, []byte(body))
			}
			assert.Equal(t, tc.state, info.CacheUsageSimulation.Presence)
			assert.Equal(t, tc.input, info.CacheUsageSimulation.HasInput)
			assert.Equal(t, tc.cache, info.CacheUsageSimulation.HasCache)
			if tc.state == "present" || tc.state == "invalid" {
				info.ObserveCacheUsage(tc.format, []byte(`{"usage":{"output_tokens":10}}`))
				assert.Equal(t, tc.state, info.CacheUsageSimulation.Presence)
				assert.Equal(t, tc.cache, info.CacheUsageSimulation.HasCache)
			}
		})
	}
}
