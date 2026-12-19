package types

import (
	"fmt"
	"slices"
	"strings"
)

const (
	MaxModelInputModalityEntries = 256
	maxInputModalityModelNameLen = 255
)

type InputModality string

const (
	InputModalityText     InputModality = "text"
	InputModalityImage    InputModality = "image"
	InputModalityDocument InputModality = "document"
	// Legacy text/image declarations never specified document support.
	InputModalityNoDocument InputModality = "no_document"
)

type ModelInputModalities map[string][]InputModality

func (m ModelInputModalities) Validate() error {
	if len(m) > MaxModelInputModalityEntries {
		return fmt.Errorf("model input modality entries cannot exceed %d", MaxModelInputModalityEntries)
	}
	for model, modalities := range m {
		trimmedModel := strings.TrimSpace(model)
		if trimmedModel == "" || trimmedModel != model || len(model) > maxInputModalityModelNameLen {
			return fmt.Errorf("invalid model input modality model: %s", model)
		}
		if len(modalities) == 0 {
			return fmt.Errorf("model input modalities cannot be empty: %s", model)
		}
		seen := make(map[InputModality]struct{}, len(modalities))
		hasText := false
		for _, modality := range modalities {
			if modality != InputModalityText && modality != InputModalityImage && modality != InputModalityDocument && modality != InputModalityNoDocument {
				return fmt.Errorf("invalid input modality %q for model %s", modality, model)
			}
			if _, exists := seen[modality]; exists {
				return fmt.Errorf("duplicate input modality %q for model %s", modality, model)
			}
			seen[modality] = struct{}{}
			if modality == InputModalityText {
				hasText = true
			}
		}
		_, allow := seen[InputModalityDocument]
		_, deny := seen[InputModalityNoDocument]
		if allow && deny {
			return fmt.Errorf("conflicting document input settings for model %s", model)
		}
		if !hasText {
			return fmt.Errorf("text input modality is required for model %s", model)
		}
	}
	return nil
}

func (m ModelInputModalities) Normalized() ModelInputModalities {
	normalized := make(ModelInputModalities, len(m))
	for model, modalities := range m {
		normalized[model] = []InputModality{InputModalityText}
		for _, modality := range []InputModality{InputModalityImage, InputModalityDocument, InputModalityNoDocument} {
			if slices.Contains(modalities, modality) {
				normalized[model] = append(normalized[model], modality)
			}
		}
	}
	return normalized
}

func (m ModelInputModalities) FilterForModels(models []string) ModelInputModalities {
	allowedModels := make(map[string]struct{}, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model != "" {
			allowedModels[model] = struct{}{}
		}
	}
	filtered := make(ModelInputModalities)
	for model, modalities := range m {
		if _, exists := allowedModels[model]; exists {
			filtered[model] = modalities
		}
	}
	return filtered
}
