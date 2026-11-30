package platform

import "testing"

func TestWorkerProfileCopiesCapabilitiesAndIncludesRequiredTaskPrivateScope(t *testing.T) {
	store := NewStore()
	input := Agent{
		Name: "capability worker", Role: "worker", Model: "gemini-3.5-flash-lite",
		Instructions: "Only produce source-backed summaries.", MaxLLMCalls: 5,
		Tools: []string{"search_web"}, MemoryScopes: []string{"project"},
	}
	created := store.CreateAgent(input)
	if !contains(created.MemoryScopes, "task-private") {
		t.Fatalf("worker result scope missing from created profile: %#v", created.MemoryScopes)
	}
	if created.Instructions != input.Instructions || created.MaxLLMCalls != 5 {
		t.Fatalf("worker runtime profile was not preserved: %+v", created)
	}
	input.Tools[0] = "host_shell"
	input.MemoryScopes[0] = "owner-global"
	created.Tools[0] = "root_shell"
	created.MemoryScopes[0] = "agent-private"
	stored, ok := store.GetAgent(created.ID)
	if !ok {
		t.Fatal("created worker disappeared")
	}
	if !contains(stored.Tools, "search_web") || contains(stored.Tools, "host_shell") || contains(stored.Tools, "root_shell") {
		t.Fatalf("worker tool allowlist was mutated through an aliased slice: %#v", stored.Tools)
	}
	if !contains(stored.MemoryScopes, "project") || !contains(stored.MemoryScopes, "task-private") || contains(stored.MemoryScopes, "owner-global") || contains(stored.MemoryScopes, "agent-private") {
		t.Fatalf("worker memory scope allowlist was mutated through an aliased slice: %#v", stored.MemoryScopes)
	}

	listed := store.Agents()
	for i := range listed {
		if listed[i].ID == created.ID {
			listed[i].Tools[0] = "list-mutated"
			listed[i].MemoryScopes[0] = "list-mutated"
		}
	}
	stored, _ = store.GetAgent(created.ID)
	if contains(stored.Tools, "list-mutated") || contains(stored.MemoryScopes, "list-mutated") {
		t.Fatalf("Agents() exposed mutable backing capability slices: %+v", stored)
	}
}
