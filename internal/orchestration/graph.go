package orchestration

import (
	"errors"
	"sort"
	"sync"
	"time"
)

var ErrDependency = errors.New("task graph dependency is not satisfied")

type Node struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Dependencies []string `json:"dependencies,omitempty"`
	Status       string   `json:"status"`
}

type Graph struct {
	mu    sync.RWMutex
	nodes map[string]Node
}

func NewGraph() *Graph { return &Graph{nodes: make(map[string]Node)} }
func (g *Graph) Add(node Node) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if node.ID == "" {
		return errors.New("node id is required")
	}
	if node.Status == "" {
		node.Status = "queued"
	}
	g.nodes[node.ID] = node
	return nil
}
func (g *Graph) Ready() []Node {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]Node, 0)
	for _, node := range g.nodes {
		if node.Status != "queued" {
			continue
		}
		ready := true
		for _, dep := range node.Dependencies {
			dependency, ok := g.nodes[dep]
			if !ok || dependency.Status != "completed" {
				ready = false
				break
			}
		}
		if ready {
			out = append(out, node)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func (g *Graph) Mark(id, status string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	node, ok := g.nodes[id]
	if !ok {
		return errors.New("node not found")
	}
	node.Status = status
	g.nodes[id] = node
	return nil
}
func (g *Graph) Snapshot() []Node {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]Node, 0, len(g.nodes))
	for _, n := range g.nodes {
		out = append(out, n)
	}
	return out
}

type Manifest struct {
	AgentID      string    `json:"agent_id"`
	TaskID       string    `json:"task_id"`
	Tools        []string  `json:"tools"`
	Permissions  []string  `json:"permissions"`
	MemoryScopes []string  `json:"memory_scopes"`
	Model        string    `json:"model"`
	TokenBudget  int       `json:"token_budget"`
	ExpiresAt    time.Time `json:"expires_at"`
	ManifestHash string    `json:"manifest_hash"`
}

type Result struct {
	AgentID         string   `json:"agent_id"`
	TaskID          string   `json:"task_id"`
	Status          string   `json:"status"`
	Summary         string   `json:"summary"`
	Artifacts       []string `json:"artifacts,omitempty"`
	TestsPassed     bool     `json:"tests_passed"`
	Blockers        []string `json:"blockers,omitempty"`
	MemoryProposals []string `json:"memory_proposals,omitempty"`
}

type Conflict struct {
	Path   string   `json:"path"`
	Owners []string `json:"owners"`
}

func DetectConflicts(artifacts map[string][]string) []Conflict {
	owners := map[string][]string{}
	for owner, paths := range artifacts {
		for _, path := range paths {
			owners[path] = append(owners[path], owner)
		}
	}
	out := make([]Conflict, 0)
	for path, list := range owners {
		if len(list) > 1 {
			out = append(out, Conflict{Path: path, Owners: list})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}
