package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newWorkspaceTestManager(t *testing.T, maxWorkspace, maxArtifacts int64, maxFiles int) *WorkspaceManager {
	t.Helper()
	manager, err := NewWorkspaceManager(WorkspaceConfig{
		Root: filepath.Join(t.TempDir(), "workspaces"), ArtifactRoot: filepath.Join(t.TempDir(), "artifacts"),
		MaxWorkspaceBytes: maxWorkspace, MaxArtifactBytes: maxArtifacts, MaxArtifactFiles: maxFiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func tarFixture(t *testing.T, entries ...struct {
	name     string
	data     string
	typeflag byte
}) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	for _, entry := range entries {
		typeflag := entry.typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		header := &tar.Header{Name: entry.name, Mode: 0o600, Size: int64(len(entry.data)), Typeflag: typeflag}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if typeflag == tar.TypeReg {
			if _, err := io.WriteString(writer, entry.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestWorkspaceManagerCreatesUniqueTaskScopedDirectories(t *testing.T) {
	manager := newWorkspaceTestManager(t, 1024, 1024, 10)
	first, err := manager.CreateWorkspace("task_123")
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.CreateWorkspace("task_123")
	if err != nil {
		t.Fatal(err)
	}
	if first.Path == second.Path {
		t.Fatal("workspace reused across separate executions")
	}
	for _, workspace := range []Workspace{first, second} {
		info, err := os.Stat(workspace.Path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("workspace permissions = %o, want 0700", info.Mode().Perm())
		}
		if !withinRoot(manager.Root(), workspace.Path) {
			t.Fatalf("workspace escaped root: %s", workspace.Path)
		}
	}
	if err := manager.RemoveWorkspace(first); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed workspace stat error = %v", err)
	}
	if _, err := os.Stat(second.Path); err != nil {
		t.Fatalf("removing one workspace affected another: %v", err)
	}
}

func TestWorkspaceManagerRejectsInvalidTaskIdentifiersAndConfiguration(t *testing.T) {
	for _, taskID := range []string{"", "..", "../escape", "/tmp/escape", "a/b", "contains spaces"} {
		t.Run("task-id-"+strings.ReplaceAll(taskID, "/", "_"), func(t *testing.T) {
			manager := newWorkspaceTestManager(t, 1024, 1024, 10)
			if _, err := manager.CreateWorkspace(taskID); err == nil {
				t.Fatalf("invalid task ID %q accepted", taskID)
			}
		})
	}
	bad := []WorkspaceConfig{
		{Root: t.TempDir(), ArtifactRoot: t.TempDir(), MaxWorkspaceBytes: 0, MaxArtifactBytes: 10, MaxArtifactFiles: 1},
		{Root: t.TempDir(), ArtifactRoot: t.TempDir(), MaxWorkspaceBytes: 10, MaxArtifactBytes: 0, MaxArtifactFiles: 1},
		{Root: t.TempDir(), ArtifactRoot: t.TempDir(), MaxWorkspaceBytes: 10, MaxArtifactBytes: 10, MaxArtifactFiles: 0},
	}
	for i, config := range bad {
		t.Run("invalid-config-"+string(rune('a'+i)), func(t *testing.T) {
			if _, err := NewWorkspaceManager(config); err == nil {
				t.Fatal("invalid workspace configuration accepted")
			}
		})
	}
}

func TestWorkspaceManagerExportsImmutableContentAddressedArtifacts(t *testing.T) {
	manager := newWorkspaceTestManager(t, 1024, 1024, 10)
	archive := tarFixture(t,
		struct {
			name, data string
			typeflag   byte
		}{name: "./reports/summary.txt", data: "verified output"},
		struct {
			name, data string
			typeflag   byte
		}{name: "./result.json", data: `{"ok":true}`},
	)
	refs, err := manager.ExportTar(context.Background(), "task_123", bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Fatalf("exported %d artifacts, want 2", len(refs))
	}
	for _, ref := range refs {
		sum := sha256.Sum256([]byte(map[string]string{"reports/summary.txt": "verified output", "result.json": `{"ok":true}`}[ref.Name]))
		if ref.SHA256 != hex.EncodeToString(sum[:]) || ref.Size <= 0 || !strings.HasPrefix(ref.ID, "sha256:") {
			t.Fatalf("invalid artifact reference: %+v", ref)
		}
		data, err := os.ReadFile(ref.Path)
		if err != nil {
			t.Fatal(err)
		}
		if sha256.Sum256(data) != sum {
			t.Fatalf("artifact bytes do not match hash for %s", ref.Name)
		}
		if info, err := os.Stat(ref.Path); err != nil || info.Mode().Perm() != 0o400 {
			t.Fatalf("artifact mode = %v, err=%v; want 0400", info.Mode(), err)
		}
	}
	second, err := manager.ExportTar(context.Background(), "task_456", bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != len(refs) || second[0].Path != refs[0].Path {
		t.Fatalf("identical content was not deduplicated: first=%+v second=%+v", refs, second)
	}
	if err := os.Chmod(refs[0].Path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(refs[0].Path, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ExportTar(context.Background(), "task_789", bytes.NewReader(archive)); err == nil {
		t.Fatal("corrupted content-addressed artifact was silently overwritten")
	}
}

func TestWorkspaceManagerRejectsArchiveTraversalAndSpecialFiles(t *testing.T) {
	tests := []struct {
		name  string
		entry struct {
			name, data string
			typeflag   byte
		}
	}{
		{name: "parent traversal", entry: struct {
			name, data string
			typeflag   byte
		}{name: "../escape", data: "x"}},
		{name: "absolute path", entry: struct {
			name, data string
			typeflag   byte
		}{name: "/tmp/escape", data: "x"}},
		{name: "symlink", entry: struct {
			name, data string
			typeflag   byte
		}{name: "link", data: "outside", typeflag: tar.TypeSymlink}},
		{name: "hardlink", entry: struct {
			name, data string
			typeflag   byte
		}{name: "link", data: "outside", typeflag: tar.TypeLink}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manager := newWorkspaceTestManager(t, 1024, 1024, 10)
			refs, err := manager.ExportTar(context.Background(), "task_123", bytes.NewReader(tarFixture(t, test.entry)))
			if err == nil || len(refs) != 0 {
				t.Fatalf("unsafe archive accepted: refs=%+v err=%v", refs, err)
			}
			entries, readErr := os.ReadDir(manager.ArtifactRoot())
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("unsafe archive published artifacts: %v", entries)
			}
		})
	}
}

func TestWorkspaceManagerEnforcesArtifactCountAndByteBudgetsAtomically(t *testing.T) {
	tests := []struct {
		name         string
		maxWorkspace int64
		maxBytes     int64
		maxFiles     int
		archive      []byte
	}{
		{name: "single artifact exceeds total bytes", maxWorkspace: 100, maxBytes: 3, maxFiles: 3, archive: tarFixture(t, struct {
			name, data string
			typeflag   byte
		}{name: "a.txt", data: "four"})},
		{name: "artifact count exceeded", maxWorkspace: 100, maxBytes: 100, maxFiles: 1, archive: tarFixture(t, struct {
			name, data string
			typeflag   byte
		}{name: "a.txt", data: "a"}, struct {
			name, data string
			typeflag   byte
		}{name: "b.txt", data: "b"})},
		{name: "one file exceeds workspace byte cap", maxWorkspace: 5, maxBytes: 100, maxFiles: 2, archive: tarFixture(t, struct {
			name, data string
			typeflag   byte
		}{name: "a.txt", data: "123456"})},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			manager := newWorkspaceTestManager(t, test.maxWorkspace, test.maxBytes, test.maxFiles)
			refs, err := manager.ExportTar(context.Background(), "task_123", bytes.NewReader(test.archive))
			if err == nil || len(refs) != 0 {
				t.Fatalf("over-budget archive accepted: refs=%+v err=%v", refs, err)
			}
			entries, readErr := os.ReadDir(manager.ArtifactRoot())
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("failed export published artifacts: %v", entries)
			}
		})
	}
}

func TestWorkspaceManagerHonorsContextCancellation(t *testing.T) {
	manager := newWorkspaceTestManager(t, 1024, 1024, 10)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	refs, err := manager.ExportTar(ctx, "task_123", bytes.NewReader(tarFixture(t, struct {
		name, data string
		typeflag   byte
	}{name: "a.txt", data: "a"})))
	if !errors.Is(err, context.Canceled) || len(refs) != 0 {
		t.Fatalf("canceled export = refs=%+v err=%v", refs, err)
	}
}

func TestArtifactStoreLockCoordinatesExportVerificationAndDeletion(t *testing.T) {
	artifactRoot := t.TempDir()
	manager, err := NewWorkspaceManager(WorkspaceConfig{Root: t.TempDir(), ArtifactRoot: artifactRoot, MaxWorkspaceBytes: 1024, MaxArtifactBytes: 1024, MaxArtifactFiles: 10})
	if err != nil {
		t.Fatal(err)
	}
	refs, err := manager.ExportTar(context.Background(), "task_123", bytes.NewReader(tarFixture(t, struct {
		name, data string
		typeflag   byte
	}{name: "out.txt", data: "verified"})))
	if err != nil || len(refs) != 1 {
		t.Fatalf("export refs=%+v err=%v", refs, err)
	}
	unlock, err := manager.AcquireArtifactStoreLock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	other, err := NewWorkspaceManager(WorkspaceConfig{Root: t.TempDir(), ArtifactRoot: artifactRoot, MaxWorkspaceBytes: 1024, MaxArtifactBytes: 1024, MaxArtifactFiles: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.AcquireArtifactStoreLock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		unlock()
		t.Fatalf("bounded lock wait error=%v want context.DeadlineExceeded", err)
	}
	if err := manager.VerifyArtifact(context.Background(), refs[0]); err != nil {
		unlock()
		t.Fatalf("verify immutable export while holding store lock: %v", err)
	}
	unlock()
	merger, err := NewProjectMerger(t.TempDir(), artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := merger.RemoveArtifact(context.Background(), refs[0].ID); err != nil {
		t.Fatalf("cross-service artifact removal: %v", err)
	}
}

func TestWorkspaceManagerWritesOnlyWithinWorkspaceBudget(t *testing.T) {
	manager := newWorkspaceTestManager(t, 5, 1024, 10)
	workspace, err := manager.CreateWorkspace("task_123")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteWorkspaceFile(context.Background(), workspace, "inputs/query.txt", strings.NewReader("1234")); err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteWorkspaceFile(context.Background(), workspace, "outputs/result.txt", strings.NewReader("xx")); err == nil {
		t.Fatal("write exceeding workspace byte budget was accepted")
	}
	if err := manager.WriteWorkspaceFile(context.Background(), workspace, "../escape.txt", strings.NewReader("x")); err == nil {
		t.Fatal("workspace path traversal was accepted")
	}
	got, err := os.ReadFile(filepath.Join(workspace.Path, "inputs/query.txt"))
	if err != nil || string(got) != "1234" {
		t.Fatalf("first workspace file = %q, err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(workspace.Path, "outputs/result.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("over-budget file exists: %v", err)
	}
}

func TestWorkspaceManagerStreamsBoundedInputsAsTar(t *testing.T) {
	manager := newWorkspaceTestManager(t, 64, 64, 3)
	workspace, err := manager.CreateWorkspace("task_123")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.WriteWorkspaceFile(context.Background(), workspace, "src/main.txt", strings.NewReader("input payload")); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := manager.WriteWorkspaceTar(context.Background(), workspace, &archive); err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(&archive)
	header, err := reader.Next()
	if err != nil || header.Name != "src/main.txt" || header.Size != int64(len("input payload")) {
		t.Fatalf("input tar header = %+v, err=%v", header, err)
	}
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != "input payload" {
		t.Fatalf("input tar payload = %q, err=%v", data, err)
	}
}
