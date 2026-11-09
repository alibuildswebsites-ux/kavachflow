package orchestration

import "testing"

func TestGraphReadyOnlyAfterDependenciesComplete(t *testing.T) {
	g := NewGraph()
	if err := g.Add(Node{ID: "research"}); err != nil {
		t.Fatal(err)
	}
	if err := g.Add(Node{ID: "build", Dependencies: []string{"research"}}); err != nil {
		t.Fatal(err)
	}
	if got := g.Ready(); len(got) != 1 || got[0].ID != "research" {
		t.Fatalf("ready before dependency completion: %#v", got)
	}
	if err := g.Mark("research", "completed"); err != nil {
		t.Fatal(err)
	}
	if got := g.Ready(); len(got) != 1 || got[0].ID != "build" {
		t.Fatalf("ready after dependency completion: %#v", got)
	}
}

func TestDetectConflicts(t *testing.T) {
	conflicts := DetectConflicts(map[string][]string{"a": {"src/a.go"}, "b": {"src/a.go", "src/b.go"}})
	if len(conflicts) != 1 || conflicts[0].Path != "src/a.go" {
		t.Fatalf("unexpected conflicts: %#v", conflicts)
	}
}
