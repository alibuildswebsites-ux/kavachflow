package main

import (
	"errors"
	"strings"
)

func parseWorkerModelAllowlist(raw, primary string) ([]string, error) {
	primary = strings.TrimSpace(primary)
	if primary == "" {
		return nil, errors.New("primary worker model is required")
	}
	models := []string{primary}
	seen := map[string]struct{}{primary: {}}
	for _, item := range strings.Split(raw, ",") {
		model := strings.TrimSpace(item)
		if model == "" {
			continue
		}
		if _, ok := seen[model]; ok {
			continue
		}
		seen[model] = struct{}{}
		models = append(models, model)
	}
	if len(models) > 16 {
		return nil, errors.New("worker model allowlist cannot exceed 16 models")
	}
	return models, nil
}
