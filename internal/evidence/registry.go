package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/webintel"
)

type Source struct {
	ID          string    `json:"id"`
	Query       string    `json:"query,omitempty"`
	URL         string    `json:"url"`
	Provider    string    `json:"provider"`
	Title       string    `json:"title"`
	Passage     string    `json:"passage"`
	ContentHash string    `json:"content_hash"`
	RetrievedAt time.Time `json:"retrieved_at"`
	Claims      []string  `json:"claims,omitempty"`
}

var ErrInvalidSource = errors.New("invalid evidence source")

type SourceRepository interface {
	ListEvidenceSources(context.Context, int, int) ([]Source, error)
	GetEvidenceSource(context.Context, string) (Source, bool, error)
	PutEvidenceSource(context.Context, Source) error
	DeleteEvidenceSource(context.Context, string) (bool, error)
}

type AuditEvent struct {
	Actor    string
	Action   string
	Decision string
	Resource string
	Result   string
}

type AuditedSourceRepository interface {
	PutEvidenceSourceWithAudit(context.Context, Source, AuditEvent) error
}

type RetentionSourceRepository interface {
	PruneEvidenceSourcesBefore(context.Context, time.Time, int, AuditEvent) (int, error)
}

type auditedWrite struct {
	repository AuditedSourceRepository
	event      AuditEvent
}

type Registry struct {
	mu      sync.RWMutex
	sources map[string]Source
	repo    SourceRepository
}

func NewRegistry() *Registry { return &Registry{sources: map[string]Source{}} }

func NewPersistentRegistry(ctx context.Context, repo SourceRepository) (*Registry, error) {
	if repo == nil {
		return nil, errors.New("evidence source repository is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &Registry{sources: map[string]Source{}, repo: repo}, nil
}

func (r *Registry) Add(source Source) (Source, error) {
	return r.AddContext(context.Background(), source)
}

func (r *Registry) AddContext(ctx context.Context, source Source) (Source, error) {
	return r.addContext(ctx, source, nil)
}

// AddAuditedContext persists the evidence record and its audit event together.
// Persistent registries must use a repository that supports the atomic write.
func (r *Registry) AddAuditedContext(ctx context.Context, source Source, event AuditEvent) (Source, error) {
	if r.repo == nil {
		return Source{}, errors.New("audited evidence requires a persistent repository")
	}
	repository, ok := r.repo.(AuditedSourceRepository)
	if !ok {
		return Source{}, errors.New("evidence repository does not support atomic audit writes")
	}
	return r.addContext(ctx, source, &auditedWrite{repository: repository, event: event})
}

func (r *Registry) addContext(ctx context.Context, source Source, audit *auditedWrite) (Source, error) {
	if err := ctx.Err(); err != nil {
		return Source{}, err
	}
	parsed, err := url.Parse(source.URL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return Source{}, fmt.Errorf("%w: URL must be public HTTP(S)", ErrInvalidSource)
	}
	if strings.TrimSpace(source.Passage) == "" {
		return Source{}, fmt.Errorf("%w: passage is required", ErrInvalidSource)
	}
	// Hash the exact passage we retain; do not trust a provider-supplied digest.
	passageHash := sha256.Sum256([]byte(source.Passage))
	source.ContentHash = hex.EncodeToString(passageHash[:])
	if source.RetrievedAt.IsZero() {
		source.RetrievedAt = time.Now().UTC()
	}
	sum := sha256.Sum256([]byte(source.URL + "\x00" + source.ContentHash))
	source.ID = hex.EncodeToString(sum[:12])
	source.Claims = append([]string(nil), source.Claims...)
	if audit != nil && audit.event.Resource == "" {
		audit.event.Resource = source.ID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.sources[source.ID]; ok && r.repo == nil {
		return existing, nil
	}
	if audit != nil {
		if err := audit.repository.PutEvidenceSourceWithAudit(ctx, source, audit.event); err != nil {
			return Source{}, err
		}
	} else if r.repo != nil {
		if err := r.repo.PutEvidenceSource(ctx, source); err != nil {
			return Source{}, err
		}
	}
	if r.repo == nil {
		r.sources[source.ID] = source
	}
	return source, nil
}

func (r *Registry) DeleteContext(ctx context.Context, sourceID string) (bool, error) {
	if strings.TrimSpace(sourceID) == "" {
		return false, errors.New("evidence source ID is required")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if r.repo != nil {
		deleted, err := r.repo.DeleteEvidenceSource(ctx, sourceID)
		if err != nil {
			return false, err
		}
		r.mu.Lock()
		delete(r.sources, sourceID)
		r.mu.Unlock()
		return deleted, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.sources[sourceID]; !ok {
		return false, nil
	}
	delete(r.sources, sourceID)
	return true, nil
}

// PruneBeforeContext removes at most limit records older than cutoff. Persistent
// repositories must commit the deletion and its audit event atomically.
func (r *Registry) PruneBeforeContext(ctx context.Context, cutoff time.Time, limit int) (int, error) {
	if r.repo == nil {
		return 0, errors.New("evidence retention requires a persistent repository")
	}
	repository, ok := r.repo.(RetentionSourceRepository)
	if !ok {
		return 0, errors.New("evidence repository does not support audited retention")
	}
	cutoff = cutoff.UTC()
	if cutoff.IsZero() || cutoff.After(time.Now().UTC()) {
		return 0, errors.New("evidence retention cutoff must be a non-future timestamp")
	}
	if limit < 1 || limit > 5000 {
		return 0, errors.New("evidence retention batch must be between 1 and 5000")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	deleted, err := repository.PruneEvidenceSourcesBefore(ctx, cutoff, limit, AuditEvent{
		Actor: "system", Action: "evidence.retention.purged", Decision: "allow",
		Resource: cutoff.Format(time.RFC3339Nano),
	})
	if err != nil {
		return 0, err
	}
	// Persistent registries read and verify against the repository directly;
	// do not retain a second in-memory copy of durable evidence.
	return deleted, nil
}

func (r *Registry) Record(ctx context.Context, item webintel.EvidenceRecord) error {
	_, err := r.AddContext(ctx, Source{Query: item.Query, URL: item.URL, Provider: item.Provider, Title: item.Title, Passage: item.Passage, ContentHash: item.ContentHash, RetrievedAt: item.RetrievedAt})
	return err
}
func (r *Registry) List() []Source {
	out, _ := r.ListContext(context.Background(), 100, 0)
	return out
}

func (r *Registry) ListContext(ctx context.Context, limit, offset int) ([]Source, error) {
	if limit < 1 || limit > 100 || offset < 0 {
		return nil, errors.New("evidence pagination requires limit 1..100 and non-negative offset")
	}
	if r.repo != nil {
		sources, err := r.repo.ListEvidenceSources(ctx, limit, offset)
		if err != nil {
			return nil, err
		}
		return sortedSources(sources), nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Source, 0, len(r.sources))
	for _, source := range r.sources {
		source.Claims = append([]string(nil), source.Claims...)
		out = append(out, source)
	}
	out = sortedSources(out)
	if offset >= len(out) {
		return []Source{}, nil
	}
	out = out[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func sortedSources(out []Source) []Source {
	sort.Slice(out, func(i, j int) bool {
		if out[i].RetrievedAt.Equal(out[j].RetrievedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].RetrievedAt.After(out[j].RetrievedAt)
	})
	return out
}
func (r *Registry) VerifyClaim(sourceID, claim string) bool {
	supported, _ := r.VerifyClaimContext(context.Background(), sourceID, claim)
	return supported
}

func (r *Registry) VerifyClaimContext(ctx context.Context, sourceID, claim string) (bool, error) {
	if r.repo != nil {
		source, ok, err := r.repo.GetEvidenceSource(ctx, sourceID)
		if err != nil || !ok {
			return false, err
		}
		return containsClaim(source, claim), nil
	}
	r.mu.RLock()
	source, ok := r.sources[sourceID]
	r.mu.RUnlock()
	if !ok {
		return false, nil
	}
	return containsClaim(source, claim), nil
}

func containsClaim(source Source, claim string) bool {
	needle := strings.ToLower(strings.TrimSpace(claim))
	if needle == "" {
		return false
	}
	return strings.Contains(strings.ToLower(source.Passage), needle)
}
