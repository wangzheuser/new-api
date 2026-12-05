package model_setting

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveSystemPromptChannelThenGlobal(t *testing.T) {
	old := systemPromptPolicy.Load()
	t.Cleanup(func() { systemPromptPolicy.Store(old) })
	require.NoError(t, SetSystemPrompt(`{"models":{"shared":"global shared","global":"global only","fallback":"global fallback"}}`))
	channel := dto.ChannelSettings{SystemPrompt: "channel default", SystemPromptOverride: false, ModelSystemPrompts: map[string]string{"shared": "channel shared", "channel-only": "channel only"}}

	prompt, prepend, source, model := ResolveSystemPrompt(channel, "shared", "", false)
	assert.Equal(t, "channel shared", prompt)
	assert.True(t, prepend)
	assert.Equal(t, "model_requested", source)
	assert.Equal(t, "shared", model)

	prompt, _, source, _ = ResolveSystemPrompt(channel, "global", "", false)
	assert.Equal(t, "global only", prompt)
	assert.Equal(t, "global_model_requested", source)

	prompt, _, source, _ = ResolveSystemPrompt(channel, "missing", "fallback", true)
	assert.Equal(t, "global fallback", prompt)
	assert.Equal(t, "global_model_attempt", source)
}

func TestParseSystemPromptValidation(t *testing.T) {
	require.NoError(t, ValidateInputPolicyOption(SystemPromptOption, `{"models":{"m":"prompt"}}`))
	require.NoError(t, ValidateInputPolicyOption(SystemPromptOption, `{"models":{"claude-*":"prompt","*":"default"}}`))
	assert.Error(t, ValidateInputPolicyOption(SystemPromptOption, `{"models":{"m":"  "}}`))
	assert.Error(t, ValidateInputPolicyOption(SystemPromptOption, `{"models":{" m":"prompt"}}`))
	for _, value := range []string{`{}`, `null`, `{"models":null}`, `{"models":[]}`} {
		assert.Error(t, ValidateInputPolicyOption(SystemPromptOption, value), value)
	}
	require.NoError(t, ValidateInputPolicyOption(SystemPromptOption, `{"models":{}}`))
}

func TestResolveSystemPromptWildcardRules(t *testing.T) {
	old := systemPromptPolicy.Load()
	t.Cleanup(func() { systemPromptPolicy.Store(old) })
	for _, tc := range []struct {
		name       string
		models     map[string]string
		model      string
		wantPrompt string
		wantRule   string
	}{
		{"exact_over_wildcard", map[string]string{"*": "default", "claude-*": "family", "claude-sonnet-5": "exact"}, "claude-sonnet-5", "exact", "claude-sonnet-5"},
		{"more_literal_characters", map[string]string{"*": "default", "claude-*": "family", "claude-sonnet-*": "sonnet"}, "claude-sonnet-5", "sonnet", "claude-sonnet-*"},
		{"fewer_stars", map[string]string{"claude-**": "two stars", "claude-*": "one star"}, "claude-opus-5", "one star", "claude-*"},
		{"star_in_requested_id", map[string]string{"claude-**": "two stars", "claude-*": "one star"}, "claude-**", "one star", "claude-*"},
		{"lexical_tie", map[string]string{"ab*": "prefix", "*bc": "suffix"}, "abc", "suffix", "*bc"},
		{"unicode_literal_count", map[string]string{"中文*": "two literals", "*abc": "three literals"}, "中文abc", "three literals", "*abc"},
		{"prefix", map[string]string{"claude-*": "family"}, "claude-opus-5", "family", "claude-*"},
		{"suffix", map[string]string{"*-thinking": "reasoning"}, "claude-opus-5-thinking", "reasoning", "*-thinking"},
		{"middle", map[string]string{"claude-*-5": "version"}, "claude-opus-5", "version", "claude-*-5"},
		{"multiple_stars", map[string]string{"claude-*-*-thinking": "reasoning"}, "claude-opus-5-thinking", "reasoning", "claude-*-*-thinking"},
		{"consecutive_stars", map[string]string{"claude-**": "family"}, "claude-opus-5", "family", "claude-**"},
		{"zero_characters", map[string]string{"claude-*": "family"}, "claude-", "family", "claude-*"},
		{"catch_all", map[string]string{"*": "default"}, "provider/model", "default", "*"},
		{"slash", map[string]string{"provider/*": "provider"}, "provider/family/model", "provider", "provider/*"},
		{"literal_metacharacters", map[string]string{`provider/[v1].+?\\*`: "literal"}, `provider/[v1].+?\\model`, "literal", `provider/[v1].+?\\*`},
		{"metacharacters_are_not_syntax", map[string]string{"claude-?*": "literal"}, "claude-opus", "", ""},
		{"case_sensitive", map[string]string{"claude-*": "family"}, "Claude-opus-5", "", ""},
		{"whole_model_prefix", map[string]string{"claude-*": "family"}, "other-claude-opus-5", "", ""},
		{"whole_model_suffix", map[string]string{"*-thinking": "reasoning"}, "model-thinking-extra", "", ""},
		{"empty_model", map[string]string{"*": "default"}, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value, err := common.Marshal(dto.ModelSystemPromptPolicy{Models: tc.models})
			require.NoError(t, err)
			require.NoError(t, SetSystemPrompt(string(value)))
			prompt, prepend, source, matchedModel := ResolveSystemPrompt(dto.ChannelSettings{}, tc.model, "", false)
			assert.Equal(t, tc.wantPrompt, prompt)
			assert.Equal(t, tc.wantRule, matchedModel)
			assert.Equal(t, tc.wantRule != "", prepend)
			assert.Equal(t, tc.wantRule != "", HasSystemPrompt(dto.ChannelSettings{}, tc.model, "", false))
			if tc.wantRule != "" {
				assert.Equal(t, "global_model_requested", source)
			} else {
				assert.Equal(t, "channel_default", source)
			}
		})
	}
}

func TestResolveSystemPromptWildcardScopeAndFallback(t *testing.T) {
	old := systemPromptPolicy.Load()
	t.Cleanup(func() { systemPromptPolicy.Store(old) })
	require.NoError(t, SetSystemPrompt(`{"models":{"claude-*":"global claude","fallback-model":"global fallback exact","fallback-*":"global fallback wildcard"}}`))
	for _, tc := range []struct {
		name      string
		channel   map[string]string
		requested string
		attempt   string
		fallback  bool
		prompt    string
		source    string
		rule      string
	}{
		{"channel_requested", map[string]string{"claude-sonnet-5": "channel requested", "fallback-model": "channel attempt"}, "claude-sonnet-5", "fallback-model", true, "channel requested", "model_requested", "claude-sonnet-5"},
		{"channel_attempt", map[string]string{"fallback-model": "channel attempt"}, "claude-sonnet-5", "fallback-model", true, "channel attempt", "model_attempt", "fallback-model"},
		{"requested_wildcard_before_attempt_exact", nil, "claude-sonnet-5", "fallback-model", true, "global claude", "global_model_requested", "claude-*"},
		{"attempt_exact", nil, "other", "fallback-model", true, "global fallback exact", "global_model_attempt", "fallback-model"},
		{"attempt_wildcard", nil, "other", "fallback-new", true, "global fallback wildcard", "global_model_attempt", "fallback-*"},
		{"no_upstream_mapping_match", nil, "other", "claude-sonnet-5", false, "channel default", "channel_default", ""},
		{"channel_wildcards_are_literal", map[string]string{"claude-*": "channel wildcard"}, "claude-sonnet-5", "", false, "global claude", "global_model_requested", "claude-*"},
		{"channel_default", nil, "other", "unmatched", true, "channel default", "channel_default", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := dto.ChannelSettings{SystemPrompt: "channel default", ModelSystemPrompts: tc.channel}
			prompt, prepend, source, rule := ResolveSystemPrompt(channel, tc.requested, tc.attempt, tc.fallback)
			assert.Equal(t, tc.prompt, prompt)
			assert.Equal(t, tc.source != "channel_default", prepend)
			assert.Equal(t, tc.source, source)
			assert.Equal(t, tc.rule, rule)
		})
	}
}

func TestSetSystemPromptReplacesWildcardRules(t *testing.T) {
	old := systemPromptPolicy.Load()
	t.Cleanup(func() { systemPromptPolicy.Store(old) })
	require.NoError(t, SetSystemPrompt(`{"models":{"*":"old default"}}`))
	require.NoError(t, SetSystemPrompt(`{"models":{"claude-*":"new family"}}`))
	assert.False(t, HasSystemPrompt(dto.ChannelSettings{}, "other", "", false))
	prompt, _, _, rule := ResolveSystemPrompt(dto.ChannelSettings{}, "claude-opus-5", "", false)
	assert.Equal(t, "new family", prompt)
	assert.Equal(t, "claude-*", rule)
	require.NoError(t, SetSystemPrompt(`{"models":{}}`))
	assert.False(t, HasSystemPrompt(dto.ChannelSettings{}, "claude-opus-5", "", false))
}
