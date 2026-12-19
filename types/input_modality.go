package types

import (
	"fmt"
	"net/http"
)

func UnsupportedInputError(modelName string, required []InputModality) *NewAPIError {
	input := "image"
	if len(required) > 1 {
		input = "combined image and document"
	} else if len(required) == 1 && required[0] == InputModalityDocument {
		input = "document"
	}
	return NewOpenAIError(fmt.Errorf("model %s has no declared %s input capability", modelName, input),
		ErrorCodeUnsupportedInputModality, http.StatusBadRequest, ErrOptionWithSkipRetry())
}
