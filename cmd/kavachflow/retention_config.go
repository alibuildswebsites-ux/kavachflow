package main

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

type evidenceRetentionConfig struct {
	Enabled  bool
	MaxAge   time.Duration
	Interval time.Duration
	Batch    int
}

const (
	defaultEvidenceRetentionInterval = time.Hour
	defaultEvidenceRetentionBatch    = 250
	maxEvidenceRetentionInterval     = 30 * 24 * time.Hour
	maxEvidenceRetentionAge          = 10 * 365 * 24 * time.Hour
	maxEvidenceRetentionBatch        = 5000
)

func parseEvidenceRetentionConfig(maxAgeValue, intervalValue, batchValue string, production bool) (evidenceRetentionConfig, error) {
	maxAgeValue = strings.TrimSpace(maxAgeValue)
	intervalValue = strings.TrimSpace(intervalValue)
	batchValue = strings.TrimSpace(batchValue)
	if maxAgeValue == "" {
		if production {
			return evidenceRetentionConfig{}, errors.New("production requires an explicit KAVACHFLOW_EVIDENCE_RETENTION_MAX_AGE policy")
		}
		if intervalValue != "" || batchValue != "" {
			return evidenceRetentionConfig{}, errors.New("retention interval and batch require an explicit maximum age")
		}
		return evidenceRetentionConfig{}, nil
	}

	maxAge, err := time.ParseDuration(maxAgeValue)
	if err != nil {
		return evidenceRetentionConfig{}, errors.New("KAVACHFLOW_EVIDENCE_RETENTION_MAX_AGE must be a valid duration")
	}
	if maxAge <= 0 || maxAge > maxEvidenceRetentionAge {
		return evidenceRetentionConfig{}, errors.New("KAVACHFLOW_EVIDENCE_RETENTION_MAX_AGE must be positive and no greater than ten years")
	}

	interval := defaultEvidenceRetentionInterval
	if intervalValue != "" {
		interval, err = time.ParseDuration(intervalValue)
		if err != nil {
			return evidenceRetentionConfig{}, errors.New("KAVACHFLOW_EVIDENCE_RETENTION_INTERVAL must be a valid duration")
		}
	}
	if interval <= 0 || interval > maxEvidenceRetentionInterval {
		return evidenceRetentionConfig{}, errors.New("KAVACHFLOW_EVIDENCE_RETENTION_INTERVAL must be positive and no greater than thirty days")
	}

	batch := defaultEvidenceRetentionBatch
	if batchValue != "" {
		batch, err = strconv.Atoi(batchValue)
		if err != nil {
			return evidenceRetentionConfig{}, errors.New("KAVACHFLOW_EVIDENCE_RETENTION_BATCH must be an integer")
		}
	}
	if batch < 1 || batch > maxEvidenceRetentionBatch {
		return evidenceRetentionConfig{}, errors.New("KAVACHFLOW_EVIDENCE_RETENTION_BATCH must be between 1 and 5000")
	}

	return evidenceRetentionConfig{Enabled: true, MaxAge: maxAge, Interval: interval, Batch: batch}, nil
}
