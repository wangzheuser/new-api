package model_setting

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
)

const SystemPromptOption = "system_prompt.policy"

type systemPromptWildcard struct {
	model   string
	prompt  string
	pattern *regexp.Regexp
}

type systemPromptSnapshot struct {
	models    map[string]string
	wildcards []systemPromptWildcard
}

var systemPromptPolicy atomic.Pointer[systemPromptSnapshot]

// ParseSystemPrompt validates a complete global model prompt policy.
func ParseSystemPrompt(value string) (*dto.ModelSystemPromptPolicy, error) {
	if len(value) > dto.MaxChannelSettingBytes {
		return nil, fmt.Errorf("system_prompt: policy exceeds 64 KiB")
	}
	var p *dto.ModelSystemPromptPolicy
	if err := common.UnmarshalJsonStr(value, &p); err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("system_prompt: policy must be an object")
	}
	if p.Models == nil {
		return nil, fmt.Errorf("system_prompt: models must be an object")
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

// SetSystemPrompt publishes one immutable global model prompt policy.
func SetSystemPrompt(value string) error {
	p, err := ParseSystemPrompt(value)
	if err != nil {
		systemPromptPolicy.Store(&systemPromptSnapshot{})
		return err
	}
	snapshot := &systemPromptSnapshot{models: make(map[string]string, len(p.Models))}
	for model, prompt := range p.Models {
		if !strings.Contains(model, "*") {
			snapshot.models[model] = prompt
			continue
		}
		// Only '*' is syntax; the entire model ID must match, including any '/' characters.
		pattern := regexp.MustCompile(`(?s)\A` + strings.ReplaceAll(regexp.QuoteMeta(model), `\*`, `.*`) + `\z`)
		snapshot.wildcards = append(snapshot.wildcards, systemPromptWildcard{model: model, prompt: prompt, pattern: pattern})
	}
	slices.SortFunc(snapshot.wildcards, func(left, right systemPromptWildcard) int {
		leftStars := strings.Count(left.model, "*")
		rightStars := strings.Count(right.model, "*")
		leftLiterals := utf8.RuneCountInString(left.model) - leftStars
		rightLiterals := utf8.RuneCountInString(right.model) - rightStars
		if order := cmp.Compare(rightLiterals, leftLiterals); order != 0 {
			return order
		}
		if order := cmp.Compare(leftStars, rightStars); order != 0 {
			return order
		}
		return strings.Compare(left.model, right.model)
	})
	systemPromptPolicy.Store(snapshot)
	return nil
}

func (p *systemPromptSnapshot) match(model string) (string, string) {
	if model == "" {
		return "", ""
	}
	if prompt, ok := p.models[model]; ok {
		return prompt, model
	}
	for _, rule := range p.wildcards {
		if rule.pattern.MatchString(model) {
			return rule.prompt, rule.model
		}
	}
	return "", ""
}

// ResolveSystemPrompt applies channel-specific model prompts before global defaults.
func ResolveSystemPrompt(channel dto.ChannelSettings, requestedModel, attemptModel string, fallbackActive bool) (string, bool, string, string) {
	if prompt, ok := channel.ModelSystemPrompts[requestedModel]; ok && strings.TrimSpace(prompt) != "" {
		return prompt, true, "model_requested", requestedModel
	}
	if fallbackActive && attemptModel != "" && attemptModel != requestedModel {
		if prompt, ok := channel.ModelSystemPrompts[attemptModel]; ok && strings.TrimSpace(prompt) != "" {
			return prompt, true, "model_attempt", attemptModel
		}
	}
	if global := systemPromptPolicy.Load(); global != nil {
		if prompt, matchedModel := global.match(requestedModel); matchedModel != "" {
			return prompt, true, "global_model_requested", matchedModel
		}
		if fallbackActive && attemptModel != "" && attemptModel != requestedModel {
			if prompt, matchedModel := global.match(attemptModel); matchedModel != "" {
				return prompt, true, "global_model_attempt", matchedModel
			}
		}
	}
	return channel.SystemPrompt, channel.SystemPromptOverride, "channel_default", ""
}

// HasSystemPrompt reports whether any effective prompt will be injected.
func HasSystemPrompt(channel dto.ChannelSettings, requestedModel, attemptModel string, fallbackActive bool) bool {
	prompt, _, _, _ := ResolveSystemPrompt(channel, requestedModel, attemptModel, fallbackActive)
	return strings.TrimSpace(prompt) != ""
}
