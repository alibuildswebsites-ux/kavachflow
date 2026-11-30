package main

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

type artifactRetentionConfig struct {
	Enabled  bool
	MaxAge   time.Duration
	Interval time.Duration
	Batch    int
}

func parseArtifactRetentionConfig(maxAgeValue, intervalValue, batchValue string, production, artifactStoreEnabled bool) (artifactRetentionConfig, error) {
	maxAgeValue, intervalValue, batchValue = strings.TrimSpace(maxAgeValue), strings.TrimSpace(intervalValue), strings.TrimSpace(batchValue)
	if maxAgeValue == "" {
		if intervalValue != "" || batchValue != "" {
			return artifactRetentionConfig{}, errors.New("artifact retention interval and batch require an explicit maximum age")
		}
		if production && artifactStoreEnabled {
			return artifactRetentionConfig{}, errors.New("production artifact storage requires an explicit KAVACHFLOW_SANDBOX_ARTIFACT_RETENTION_MAX_AGE policy")
		}
		return artifactRetentionConfig{}, nil
	}
	maxAge, err := time.ParseDuration(maxAgeValue)
	if err != nil || maxAge <= 0 || maxAge > maxEvidenceRetentionAge {
		return artifactRetentionConfig{}, errors.New("KAVACHFLOW_SANDBOX_ARTIFACT_RETENTION_MAX_AGE must be positive and no greater than ten years")
	}
	if !artifactStoreEnabled {
		return artifactRetentionConfig{}, errors.New("sandbox artifact retention requires configured artifact storage")
	}
	interval := defaultEvidenceRetentionInterval
	if intervalValue != "" {
		interval, err = time.ParseDuration(intervalValue)
		if err != nil {
			return artifactRetentionConfig{}, errors.New("KAVACHFLOW_SANDBOX_ARTIFACT_RETENTION_INTERVAL must be a valid duration")
		}
	}
	if interval <= 0 || interval > maxEvidenceRetentionInterval {
		return artifactRetentionConfig{}, errors.New("KAVACHFLOW_SANDBOX_ARTIFACT_RETENTION_INTERVAL must be positive and no greater than thirty days")
	}
	batch := defaultEvidenceRetentionBatch
	if batchValue != "" {
		batch, err = strconv.Atoi(batchValue)
		if err != nil {
			return artifactRetentionConfig{}, errors.New("KAVACHFLOW_SANDBOX_ARTIFACT_RETENTION_BATCH must be an integer")
		}
	}
	if batch < 1 || batch > maxEvidenceRetentionBatch {
		return artifactRetentionConfig{}, errors.New("KAVACHFLOW_SANDBOX_ARTIFACT_RETENTION_BATCH must be between 1 and 5000")
	}
	return artifactRetentionConfig{Enabled: true, MaxAge: maxAge, Interval: interval, Batch: batch}, nil
}
