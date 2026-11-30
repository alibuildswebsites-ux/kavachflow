package platform

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

type AgentMessageArtifactReference struct {
	ProposalID    string `json:"proposal_id"`
	ContentSHA256 string `json:"content_sha256"`
}

type AgentMessageEvidenceReference struct {
	EvidenceID  string `json:"evidence_id"`
	ContentHash string `json:"content_hash"`
}

type AgentMessagePayload struct {
	Summary    string                          `json:"summary,omitempty"`
	Artifacts  []AgentMessageArtifactReference `json:"artifacts,omitempty"`
	Evidence   []AgentMessageEvidenceReference `json:"evidence,omitempty"`
	Blockers   []string                        `json:"blockers,omitempty"`
	Reason     string                          `json:"reason,omitempty"`
	BlockedOn  string                          `json:"blocked_on,omitempty"`
	NeedsOwner *bool                           `json:"needs_owner,omitempty"`
	Questions  []string                        `json:"questions,omitempty"`
	Criteria   []int                           `json:"criteria,omitempty"`
	Context    string                          `json:"context,omitempty"`
}

// ValidateAgentMessageContent applies type-specific schemas to report messages.
// Coordination stays plain text for compatibility with already deployed
// callers. Typed report content is strict JSON with no unknown properties.
func ValidateAgentMessageContent(kind, content string) error {
	if strings.TrimSpace(content) == "" || len(content) > 4000 {
		return errors.New("agent message content must be between 1 and 4000 bytes")
	}
	if kind == "coordination" || kind == "request" || kind == "reply" {
		return nil
	}
	if kind != "result" && kind != "blocker" && kind != "review_request" {
		return errors.New("agent message kind is invalid")
	}
	if _, err := ParseAgentMessagePayload(kind, content); err != nil {
		return err
	}
	return nil
}

// ParseAgentMessagePayload returns a fully validated typed report. The
// repository still has to resolve artifact and acceptance-criterion references
// against durable task-tree state before accepting the message.
func ParseAgentMessagePayload(kind, content string) (AgentMessagePayload, error) {
	if strings.TrimSpace(content) == "" || len(content) > 4000 {
		return AgentMessagePayload{}, errors.New("agent message content must be between 1 and 4000 bytes")
	}
	if kind == "coordination" || kind == "request" || kind == "reply" {
		return AgentMessagePayload{}, nil
	}
	if kind != "result" && kind != "blocker" && kind != "review_request" {
		return AgentMessagePayload{}, errors.New("agent message kind is invalid")
	}
	if err := validateStrictJSONNames(content); err != nil {
		return AgentMessagePayload{}, fmt.Errorf("%s message content must use unambiguous JSON fields: %w", kind, err)
	}
	decoder := json.NewDecoder(bytes.NewBufferString(content))
	decoder.DisallowUnknownFields()
	var payload AgentMessagePayload
	if err := decoder.Decode(&payload); err != nil {
		return AgentMessagePayload{}, fmt.Errorf("%s message content must match its JSON payload schema: %w", kind, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return AgentMessagePayload{}, errors.New("agent message payload must contain exactly one JSON value")
	}
	if len(payload.Artifacts) > 20 || len(payload.Evidence) > 20 || len(payload.Blockers) > 20 || len(payload.Questions) > 20 || len(payload.Criteria) > 50 {
		return AgentMessagePayload{}, errors.New("agent message payload arrays exceed their entry limits")
	}
	for _, values := range [][]string{payload.Blockers, payload.Questions} {
		for _, value := range values {
			if strings.TrimSpace(value) == "" || len(value) > 512 {
				return AgentMessagePayload{}, errors.New("agent message payload entries must contain 1 to 512 bytes")
			}
		}
	}
	seenCriteria := make(map[int]struct{}, len(payload.Criteria))
	for _, index := range payload.Criteria {
		if index < 1 || index > 50 {
			return AgentMessagePayload{}, errors.New("review criterion indexes must be between 1 and 50")
		}
		if _, duplicate := seenCriteria[index]; duplicate {
			return AgentMessagePayload{}, errors.New("review criterion indexes must be unique")
		}
		seenCriteria[index] = struct{}{}
	}
	seenArtifacts := make(map[string]struct{}, len(payload.Artifacts))
	for _, artifact := range payload.Artifacts {
		if len(artifact.ProposalID) != 24 || len(artifact.ContentSHA256) != 64 {
			return AgentMessagePayload{}, errors.New("artifact references require a 24-character proposal ID and SHA-256 digest")
		}
		if _, err := hex.DecodeString(artifact.ProposalID); err != nil {
			return AgentMessagePayload{}, errors.New("artifact proposal ID must be lowercase hexadecimal")
		}
		if strings.ToLower(artifact.ProposalID) != artifact.ProposalID {
			return AgentMessagePayload{}, errors.New("artifact proposal ID must be lowercase hexadecimal")
		}
		if _, duplicate := seenArtifacts[artifact.ProposalID]; duplicate {
			return AgentMessagePayload{}, errors.New("artifact proposal references must be unique")
		}
		seenArtifacts[artifact.ProposalID] = struct{}{}
		if _, err := hex.DecodeString(artifact.ContentSHA256); err != nil || strings.ToLower(artifact.ContentSHA256) != artifact.ContentSHA256 {
			return AgentMessagePayload{}, errors.New("artifact SHA-256 digest must be lowercase hexadecimal")
		}
	}
	seenEvidence := make(map[string]struct{}, len(payload.Evidence))
	for _, source := range payload.Evidence {
		if len(source.EvidenceID) != 24 || len(source.ContentHash) != 64 {
			return AgentMessagePayload{}, errors.New("evidence references require a 24-character source ID and SHA-256 content hash")
		}
		if _, err := hex.DecodeString(source.EvidenceID); err != nil || strings.ToLower(source.EvidenceID) != source.EvidenceID {
			return AgentMessagePayload{}, errors.New("evidence source ID must be lowercase hexadecimal")
		}
		if _, duplicate := seenEvidence[source.EvidenceID]; duplicate {
			return AgentMessagePayload{}, errors.New("evidence source references must be unique")
		}
		seenEvidence[source.EvidenceID] = struct{}{}
		if _, err := hex.DecodeString(source.ContentHash); err != nil || strings.ToLower(source.ContentHash) != source.ContentHash {
			return AgentMessagePayload{}, errors.New("evidence content hash must be lowercase hexadecimal")
		}
	}
	for _, value := range []string{payload.Summary, payload.Reason, payload.BlockedOn, payload.Context} {
		if len(value) > 1500 {
			return AgentMessagePayload{}, errors.New("agent message payload text fields may not exceed 1500 bytes")
		}
	}
	switch kind {
	case "result":
		if strings.TrimSpace(payload.Summary) == "" || payload.Reason != "" || payload.BlockedOn != "" || payload.NeedsOwner != nil || len(payload.Questions) != 0 || len(payload.Criteria) != 0 {
			return AgentMessagePayload{}, errors.New("result payload requires summary and may contain only summary, artifact/evidence references, blockers and context")
		}
	case "blocker":
		if strings.TrimSpace(payload.Reason) == "" || payload.Summary != "" || len(payload.Artifacts) != 0 || len(payload.Evidence) != 0 || len(payload.Blockers) != 0 || len(payload.Questions) != 0 || len(payload.Criteria) != 0 {
			return AgentMessagePayload{}, errors.New("blocker payload requires reason and may contain only reason, blocked_on, needs_owner and context")
		}
	case "review_request":
		if strings.TrimSpace(payload.Summary) == "" || len(payload.Questions) == 0 || len(payload.Criteria) == 0 || payload.Reason != "" || payload.BlockedOn != "" || payload.NeedsOwner != nil || len(payload.Artifacts) != 0 || len(payload.Evidence) != 0 || len(payload.Blockers) != 0 {
			return AgentMessagePayload{}, errors.New("review_request payload requires summary, acceptance-criterion indexes and questions")
		}
	}
	return payload, nil
}

func validateStrictJSONNames(content string) error {
	decoder := json.NewDecoder(bytes.NewBufferString(content))
	decoder.UseNumber()
	var scanValue func(bool) error
	scanValue = func(topLevel bool) error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, composite := token.(json.Delim)
		if !composite {
			return nil
		}
		switch delimiter {
		case '{':
			seen := make(map[string]struct{})
			for decoder.More() {
				keyToken, keyErr := decoder.Token()
				if keyErr != nil {
					return keyErr
				}
				key, ok := keyToken.(string)
				if !ok {
					return errors.New("object key must be a string")
				}
				if _, duplicate := seen[key]; duplicate {
					return errors.New("duplicate object field")
				}
				seen[key] = struct{}{}
				if !allowedAgentMessageField(key) {
					return errors.New("field name has unsupported casing or is unknown")
				}
				if err := scanValue(false); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		case '[':
			for decoder.More() {
				if err := scanValue(false); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		default:
			return errors.New("unexpected JSON delimiter")
		}
	}
	if err := scanValue(true); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("payload must contain exactly one JSON value")
	}
	return nil
}

func allowedAgentMessageField(key string) bool {
	switch key {
	case "summary", "artifacts", "evidence", "blockers", "reason", "blocked_on", "needs_owner", "questions", "criteria", "context", "proposal_id", "content_sha256", "evidence_id", "content_hash":
		return true
	default:
		return false
	}
}
