package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func putTestArtifact(t *testing.T, root, content string) string {
	t.Helper()
	digest := sha256.Sum256([]byte(content))
	hexDigest := hex.EncodeToString(digest[:])
	directory := filepath.Join(root, "objects", hexDigest[:2])
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, hexDigest), []byte(content), 0o400); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + hexDigest
}

func contentHash(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func TestProjectMergerAppliesApprovedContentWithAtomicBaseHashCheck(t *testing.T) {
	ctx := context.Background()
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	target := filepath.Join(projectRoot, "internal", "service.go")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	const original = "package old\n"
	if err := os.WriteFile(target, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o640); err != nil {
		t.Fatal(err)
	}
	artifactID := putTestArtifact(t, artifactRoot, "package updated\n")
	merger, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	result, err := merger.ApplyApprovedArtifact(ctx, artifactID, "internal/service.go", contentHash(original))
	if err != nil {
		t.Fatal(err)
	}
	if result != contentHash("package updated\n") {
		t.Fatalf("applied hash=%s want %s", result, contentHash("package updated\n"))
	}
	written, err := os.ReadFile(target)
	if err != nil || string(written) != "package updated\n" {
		t.Fatalf("target content=%q err=%v", written, err)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("existing file mode was not preserved: info=%v err=%v", info, err)
	}
	// An API retry after the file rename but before the DB state update is
	// idempotent: it recognizes the exact artifact already installed.
	if _, err := merger.ApplyApprovedArtifact(ctx, artifactID, "internal/service.go", contentHash(original)); err != nil {
		t.Fatalf("idempotent apply retry failed: %v", err)
	}
}

func TestProjectMergerRejectsStaleBaseHashAndUnexpectedExistingFiles(t *testing.T) {
	ctx := context.Background()
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	artifactID := putTestArtifact(t, artifactRoot, "new contents")
	merger, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectRoot, "existing.txt"), []byte("changed elsewhere"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := merger.ApplyApprovedArtifact(ctx, artifactID, "existing.txt", contentHash("old contents")); !errors.Is(err, ErrMergeBaseConflict) {
		t.Fatalf("stale base error=%v want ErrMergeBaseConflict", err)
	}
	if _, err := merger.ApplyApprovedArtifact(ctx, artifactID, "existing.txt", ""); !errors.Is(err, ErrMergeBaseConflict) {
		t.Fatalf("unconditional replacement error=%v want ErrMergeBaseConflict", err)
	}
	if _, err := merger.ApplyApprovedArtifact(ctx, artifactID, "new.txt", contentHash("expected existing file")); !errors.Is(err, ErrMergeBaseConflict) {
		t.Fatalf("create with nonempty expected base error=%v want conflict", err)
	}
	if _, err := merger.ApplyApprovedArtifact(ctx, artifactID, "new.txt", ""); err != nil {
		t.Fatalf("create new file with empty base hash failed: %v", err)
	}
}

func TestProjectMergerRejectsUnsafePathsInvalidArtifactsAndOversizedContent(t *testing.T) {
	ctx := context.Background()
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	merger, err := NewProjectMerger(projectRoot, artifactRoot, 4)
	if err != nil {
		t.Fatal(err)
	}
	artifactID := putTestArtifact(t, artifactRoot, "too long")
	for _, target := range []string{"../outside", "/etc/passwd", "a\\b", "a//b", ".", strings.Repeat("a", 513)} {
		if _, err := merger.ApplyApprovedArtifact(ctx, artifactID, target, ""); err == nil {
			t.Errorf("unsafe target path %q was accepted", target)
		}
	}
	if _, err := merger.ApplyApprovedArtifact(ctx, "../../etc/passwd", "safe.txt", ""); err == nil {
		t.Fatal("invalid content-addressed artifact ID accepted")
	}
	if _, err := merger.ApplyApprovedArtifact(ctx, artifactID, "safe.txt", ""); err == nil {
		t.Fatal("artifact larger than the configured merge size limit accepted")
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(projectRoot, "escape")); err != nil {
		t.Fatal(err)
	}
	largeEnoughArtifact := putTestArtifact(t, artifactRoot, "tiny")
	if _, err := merger.ApplyApprovedArtifact(ctx, largeEnoughArtifact, "escape/secret.txt", ""); err == nil {
		t.Fatal("project-root symlink escape was accepted")
	}
	if value, err := os.ReadFile(filepath.Join(outside, "secret.txt")); err != nil || string(value) != "secret" {
		t.Fatalf("outside file was modified: %q err=%v", value, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := merger.ApplyApprovedArtifact(cancelled, largeEnoughArtifact, "safe.txt", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled merge error=%v want context.Canceled", err)
	}
}

func TestProjectMergerReadsOnlyBoundedRegularFilesWithinProject(t *testing.T) {
	projectRoot := t.TempDir()
	artifactRoot := t.TempDir()
	if err := os.Mkdir(filepath.Join(projectRoot, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectRoot, "src", "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(projectRoot, "src", "link.go")); err != nil {
		t.Fatal(err)
	}
	merger, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	got, err := merger.ReadProjectFile(context.Background(), "src/main.go", 100)
	if err != nil || string(got) != "package main\n" {
		t.Fatalf("read=%q err=%v", got, err)
	}
	for _, path := range []string{"../outside.txt", "src/link.go", "missing.txt"} {
		if _, err := merger.ReadProjectFile(context.Background(), path, 100); err == nil {
			t.Errorf("unsafe or missing path %q was readable", path)
		}
	}
	if _, err := merger.ReadProjectFile(context.Background(), "src/main.go", 2); err == nil {
		t.Fatal("oversized read was accepted")
	}
	if _, err := merger.ReadProjectFile(context.Background(), "src/main.go", 1<<20+1); err == nil {
		t.Fatal("read limit above hard maximum was accepted")
	}
}

func TestScanOldArtifactObjectsIsBoundedAndRejectsUnsafeCursor(t *testing.T) {
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	merger, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{putTestArtifact(t, artifactRoot, "legacy one"), putTestArtifact(t, artifactRoot, "legacy two")}
	for _, id := range ids {
		digest := strings.TrimPrefix(id, "sha256:")
		path := filepath.Join(artifactRoot, "objects", digest[:2], digest)
		old := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	page, cursor, exhausted, err := merger.ScanOldArtifactObjects(context.Background(), time.Now().Add(-24*time.Hour), "", 1)
	if err != nil || exhausted || len(page) != 1 || cursor == "" {
		t.Fatalf("first scan page=%+v cursor=%q exhausted=%v err=%v", page, cursor, exhausted, err)
	}
	second, next, done, err := merger.ScanOldArtifactObjects(context.Background(), time.Now().Add(-24*time.Hour), cursor, 1)
	if err != nil || !done || len(second) != 1 || next != "" || second[0].ID == page[0].ID {
		t.Fatalf("second scan page=%+v cursor=%q exhausted=%v err=%v", second, next, done, err)
	}
	if _, _, _, err := merger.ScanOldArtifactObjects(context.Background(), time.Now(), "../escape", 1); err == nil {
		t.Fatal("unsafe artifact cursor was accepted")
	}
}

func TestProjectMergerRemovesOnlyVerifiedImmutableArtifactsAndRetriesMissingObjects(t *testing.T) {
	ctx := context.Background()
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	artifactID := putTestArtifact(t, artifactRoot, "retained output")
	merger, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := merger.RemoveArtifact(ctx, artifactID); err != nil {
		t.Fatalf("remove verified artifact: %v", err)
	}
	if _, err := merger.ReadArtifact(ctx, artifactID); err == nil {
		t.Fatal("removed artifact remained readable")
	}
	if err := merger.RemoveArtifact(ctx, artifactID); err != nil {
		t.Fatalf("idempotent removal retry: %v", err)
	}
	otherArtifact := putTestArtifact(t, artifactRoot, "tampered output")
	digest := strings.TrimPrefix(otherArtifact, "sha256:")
	if err := os.Chmod(filepath.Join(artifactRoot, "objects", digest[:2], digest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := merger.RemoveArtifact(ctx, otherArtifact); err == nil {
		t.Fatal("mutable artifact was removed")
	}
}

func TestProjectMergerSerializesConcurrentUpdatesAcrossInstances(t *testing.T) {
	ctx := context.Background()
	projectRoot, artifactRoot := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(projectRoot, "main.go"), []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	firstID := putTestArtifact(t, artifactRoot, "first version")
	secondID := putTestArtifact(t, artifactRoot, "second version")
	first, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewProjectMerger(projectRoot, artifactRoot, 1024)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wait sync.WaitGroup
	for _, merger := range []*ProjectMerger{first, second} {
		merger := merger
		artifactID := firstID
		if merger == second {
			artifactID = secondID
		}
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, err := merger.ApplyApprovedArtifact(ctx, artifactID, "main.go", contentHash("base"))
			results <- err
		}()
	}
	close(start)
	wait.Wait()
	close(results)
	successes, conflicts := 0, 0
	for err := range results {
		if err == nil {
			successes++
		} else if errors.Is(err, ErrMergeBaseConflict) {
			conflicts++
		} else {
			t.Fatalf("unexpected concurrent merge error: %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("merge outcomes success=%d conflicts=%d want one each", successes, conflicts)
	}
}
