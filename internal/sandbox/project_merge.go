package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/alibuildswebsites-ux/kavachflow/internal/platform"
)

var ErrMergeBaseConflict = errors.New("project file changed since the merge proposal was created")
var artifactShardPattern = regexp.MustCompile(`^[a-f0-9]{2}$`)
var artifactCursorPattern = regexp.MustCompile(`^[a-f0-9]{2}/[a-f0-9]{64}$`)

const DefaultMaxMergeBytes int64 = 25 * 1024 * 1024

type ProjectMerger struct {
	projectRoot  string
	artifactRoot string
	maxBytes     int64
}

func NewProjectMerger(projectRoot, artifactRoot string, maxBytes int64) (*ProjectMerger, error) {
	if maxBytes <= 0 || maxBytes > 256*1024*1024 {
		return nil, errors.New("project merge byte limit must be between 1 byte and 256 MiB")
	}
	projectRoot, err := canonicalMergeRoot(projectRoot)
	if err != nil {
		return nil, fmt.Errorf("project root: %w", err)
	}
	artifactRoot, err = canonicalMergeRoot(artifactRoot)
	if err != nil {
		return nil, fmt.Errorf("artifact root: %w", err)
	}
	if projectRoot == artifactRoot || withinRoot(projectRoot, artifactRoot) || withinRoot(artifactRoot, projectRoot) {
		return nil, errors.New("project and artifact roots must be separate directory trees")
	}
	return &ProjectMerger{projectRoot: projectRoot, artifactRoot: artifactRoot, maxBytes: maxBytes}, nil
}

func canonicalMergeRoot(name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("directory path is required")
	}
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() || resolved == string(filepath.Separator) {
		return "", errors.New("directory must be an existing non-root directory")
	}
	return resolved, nil
}

// ApplyApprovedArtifact installs one verified content-addressed object. The
// base digest is a compare-and-swap precondition: an empty base means the file
// must not exist. A same-content retry is idempotent, which allows the caller
// to recover if the process stops after the filesystem rename but before the
// database records the proposal as applied.
func (m *ProjectMerger) ApplyApprovedArtifact(ctx context.Context, artifactID, targetPath, baseSHA256 string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, err := platform.NormalizeProjectPath(targetPath)
	if err != nil {
		return "", err
	}
	artifactHash, err := parseArtifactID(artifactID)
	if err != nil {
		return "", err
	}
	if baseSHA256 != "" && !validMergeDigest(baseSHA256) {
		return "", errors.New("base SHA-256 digest is invalid")
	}
	content, digest, err := m.readArtifact(ctx, artifactHash)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	unlock, err := m.lockTarget(ctx, path)
	if err != nil {
		return "", err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(m.projectRoot)
	if err != nil {
		return "", fmt.Errorf("open configured project root: %w", err)
	}
	defer root.Close()

	mode := os.FileMode(0o644)
	currentHash, exists, err := hashProjectFile(root, path, m.maxBytes)
	if err != nil {
		return "", err
	}
	if exists {
		if currentHash == digest {
			return digest, nil
		}
		if baseSHA256 == "" || currentHash != baseSHA256 {
			return "", ErrMergeBaseConflict
		}
		parent := filepath.ToSlash(filepath.Dir(filepath.FromSlash(path)))
		if parent != "." {
			file, openErr := root.Open(parent)
			if openErr != nil {
				return "", fmt.Errorf("open target parent directory: %w", openErr)
			}
			info, statErr := file.Stat()
			_ = file.Close()
			if statErr != nil || !info.IsDir() {
				return "", errors.New("target parent is not a directory")
			}
		}
		// Preserve regular-file permissions while never carrying setuid/setgid bits.
		targetInfo, statErr := root.Stat(path)
		if statErr != nil || !targetInfo.Mode().IsRegular() {
			return "", errors.New("merge target must be a regular file")
		}
		mode = targetInfo.Mode().Perm()
	} else if baseSHA256 != "" {
		return "", ErrMergeBaseConflict
	}

	parent := filepath.ToSlash(filepath.Dir(filepath.FromSlash(path)))
	if parent != "." {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return "", fmt.Errorf("create project target directories: %w", err)
		}
	}
	temporary := filepath.ToSlash(filepath.Join(filepath.Dir(filepath.FromSlash(path)), ".kavachflow-merge-"+platform.NewTaskID()+".tmp"))
	temporary = strings.TrimPrefix(temporary, "./")
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return "", fmt.Errorf("create temporary project file: %w", err)
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		_ = root.Remove(temporary)
		return "", fmt.Errorf("set approved project file permissions: %w", err)
	}
	removeTemporary := true
	defer func() {
		_ = file.Close()
		if removeTemporary {
			_ = root.Remove(temporary)
		}
	}()
	written, writeErr := io.Copy(file, bytes.NewReader(content))
	if writeErr != nil || written != int64(len(content)) {
		if writeErr != nil {
			return "", fmt.Errorf("write merged artifact: %w", writeErr)
		}
		return "", errors.New("merged artifact was not fully written")
	}
	if err := file.Sync(); err != nil {
		return "", fmt.Errorf("sync temporary project file: %w", err)
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("close temporary project file: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := root.Rename(temporary, path); err != nil {
		return "", fmt.Errorf("atomically install approved artifact: %w", err)
	}
	removeTemporary = false
	directory, err := root.Open(parent)
	if err != nil {
		return "", err
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	if syncErr != nil {
		return "", fmt.Errorf("sync project target directory: %w", syncErr)
	}
	if closeErr != nil {
		return "", closeErr
	}
	return digest, nil
}

// ReadArtifact returns a verified copy of an immutable artifact for an
// owner-facing preview or download. Callers must first authorize access to the
// artifact through a task or merge-proposal record; the content address alone
// is not an authorization token.
func (m *ProjectMerger) ReadArtifact(ctx context.Context, artifactID string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	release, err := m.AcquireArtifactStoreLock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	hash, err := parseArtifactID(artifactID)
	if err != nil {
		return nil, err
	}
	content, _, err := m.readArtifact(ctx, hash)
	if err != nil {
		return nil, err
	}
	return content, nil
}

// ReadProjectFile returns one bounded regular file from the configured project.
// os.Root keeps traversal and symlink resolution inside the owner-selected root;
// links are rejected explicitly so a granted path cannot alias another file.
func (m *ProjectMerger) ReadProjectFile(ctx context.Context, targetPath string, maxBytes int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxBytes < 1 || maxBytes > 1<<20 {
		return nil, errors.New("project read limit must be between 1 byte and 1 MiB")
	}
	name, err := platform.NormalizeProjectPath(targetPath)
	if err != nil {
		return nil, err
	}
	unlock, err := m.lockTarget(ctx, name)
	if err != nil {
		return nil, err
	}
	defer unlock()
	root, err := os.OpenRoot(m.projectRoot)
	if err != nil {
		return nil, fmt.Errorf("open configured project root: %w", err)
	}
	defer root.Close()
	current := root
	ownedRoots := make([]*os.Root, 0)
	defer func() {
		for _, item := range ownedRoots {
			_ = item.Close()
		}
	}()
	parts := strings.Split(name, "/")
	for _, part := range parts[:len(parts)-1] {
		info, err := current.Lstat(part)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, errors.New("project path contains a symlink or non-directory component")
		}
		next, err := current.OpenRoot(part)
		if err != nil {
			return nil, err
		}
		ownedRoots = append(ownedRoots, next)
		current = next
	}
	leaf := parts[len(parts)-1]
	info, err := current.Lstat(leaf)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errors.New("project path is not a regular non-symlink file")
	}
	if info.Size() > maxBytes {
		return nil, errors.New("project file exceeds the read limit")
	}
	file, err := current.Open(leaf)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || opened.Size() != info.Size() {
		return nil, errors.New("project file changed during read")
	}
	data, err := io.ReadAll(io.LimitReader(&contextReader{ctx: ctx, reader: file}, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes || int64(len(data)) != info.Size() {
		return nil, errors.New("project file changed or exceeded the read limit")
	}
	return data, ctx.Err()
}

func (m *ProjectMerger) AcquireArtifactStoreLock(ctx context.Context) (func(), error) {
	return acquireArtifactStoreLock(ctx, m.artifactRoot)
}

// RemoveArtifact deletes one verified immutable object using paths rooted at
// the configured artifact directory. A missing object is treated as success
// so deletion can recover after a process exits between unlink and DB finalize.
func (m *ProjectMerger) RemoveArtifact(ctx context.Context, artifactID string) error {
	release, err := m.AcquireArtifactStoreLock(ctx)
	if err != nil {
		return err
	}
	defer release()
	return m.removeArtifactLocked(ctx, artifactID)
}

// ScanOldArtifactObjects returns a bounded page of immutable objects whose
// files predate cutoff. The opaque cursor is a validated shard/name pair; the
// caller persists it and must hold the artifact-store lock while scanning and
// acting on the page.
func (m *ProjectMerger) ScanOldArtifactObjects(ctx context.Context, cutoff time.Time, after string, scanLimit int) ([]ArtifactRef, string, bool, error) {
	if cutoff.IsZero() || cutoff.After(time.Now().UTC()) || scanLimit < 1 || scanLimit > 100000 {
		return nil, after, false, errors.New("artifact reconciliation cutoff or scan limit is invalid")
	}
	if after != "" && !artifactCursorPattern.MatchString(after) {
		return nil, after, false, errors.New("artifact reconciliation cursor is invalid")
	}
	root, err := os.OpenRoot(m.artifactRoot)
	if err != nil {
		return nil, after, false, err
	}
	defer root.Close()
	objects, err := root.Open("objects")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", true, nil
		}
		return nil, after, false, err
	}
	defer objects.Close()
	shards, err := objects.ReadDir(-1)
	if err != nil {
		return nil, after, false, err
	}
	sort.Slice(shards, func(i, j int) bool { return shards[i].Name() < shards[j].Name() })
	items := make([]ArtifactRef, 0)
	cursor := after
	scanned := 0
	for _, shard := range shards {
		if err := ctx.Err(); err != nil {
			return nil, cursor, false, err
		}
		shardName := shard.Name()
		if !artifactShardPattern.MatchString(shardName) || !shard.IsDir() {
			continue
		}
		shardDir, err := root.Open(filepath.ToSlash(filepath.Join("objects", shardName)))
		if err != nil {
			return nil, cursor, false, err
		}
		shardRoot, err := root.OpenRoot(filepath.ToSlash(filepath.Join("objects", shardName)))
		if err != nil {
			_ = shardDir.Close()
			return nil, cursor, false, err
		}
		entries, readErr := shardDir.ReadDir(-1)
		if readErr != nil {
			_ = shardDir.Close()
			_ = shardRoot.Close()
			return nil, cursor, false, readErr
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			name := entry.Name()
			key := shardName + "/" + name
			if key <= after || !validMergeDigest(name) {
				continue
			}
			if scanned >= scanLimit {
				_ = shardDir.Close()
				_ = shardRoot.Close()
				return items, cursor, false, nil
			}
			cursor = key
			scanned++
			if err := ctx.Err(); err != nil {
				_ = shardDir.Close()
				_ = shardRoot.Close()
				return nil, cursor, false, err
			}
			info, err := shardRoot.Lstat(name)
			if err != nil {
				_ = shardDir.Close()
				_ = shardRoot.Close()
				return nil, cursor, false, err
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > 1<<30 || info.Mode().Perm()&0o222 != 0 || info.ModTime().After(cutoff) {
				continue
			}
			items = append(items, ArtifactRef{ID: "sha256:" + name, SHA256: name, Size: info.Size()})
		}
		if err := shardDir.Close(); err != nil {
			_ = shardRoot.Close()
			return nil, cursor, false, err
		}
		if err := shardRoot.Close(); err != nil {
			return nil, cursor, false, err
		}
	}
	return items, "", true, nil
}

func (m *ProjectMerger) removeArtifactLocked(ctx context.Context, artifactID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	digest, err := parseArtifactID(artifactID)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(m.artifactRoot)
	if err != nil {
		return fmt.Errorf("open artifact root: %w", err)
	}
	defer root.Close()
	relative := filepath.ToSlash(filepath.Join("objects", digest[:2], digest))
	file, err := root.Open(relative)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open artifact for deletion: %w", err)
	}
	info, statErr := file.Stat()
	if statErr != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > 1<<30 || info.Mode().Perm()&0o222 != 0 {
		_ = file.Close()
		return errors.New("artifact is not an immutable regular file within the 1 GiB storage limit")
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, io.LimitReader(file, 1<<30+1)); err != nil {
		_ = file.Close()
		return fmt.Errorf("verify artifact before deletion: %w", err)
	}
	if err := file.Close(); err != nil {
		return err
	}
	if hex.EncodeToString(hasher.Sum(nil)) != digest {
		return errors.New("artifact content does not match its SHA-256 address")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.Remove(relative); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove immutable artifact: %w", err)
	}
	directory, err := root.Open(filepath.ToSlash(filepath.Join("objects", digest[:2])))
	if err != nil {
		return fmt.Errorf("open artifact shard for sync: %w", err)
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	if syncErr != nil {
		return fmt.Errorf("sync artifact shard after deletion: %w", syncErr)
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}

func parseArtifactID(value string) (string, error) {
	if !strings.HasPrefix(value, "sha256:") {
		return "", errors.New("artifact ID must be a sha256 content address")
	}
	digest := strings.TrimPrefix(value, "sha256:")
	if !validMergeDigest(digest) {
		return "", errors.New("artifact ID contains an invalid SHA-256 digest")
	}
	return digest, nil
}

func validMergeDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, character := range value {
		if !(character >= '0' && character <= '9') && !(character >= 'a' && character <= 'f') {
			return false
		}
	}
	return true
}

func (m *ProjectMerger) readArtifact(ctx context.Context, digest string) ([]byte, string, error) {
	root, err := os.OpenRoot(m.artifactRoot)
	if err != nil {
		return nil, "", fmt.Errorf("open artifact root: %w", err)
	}
	defer root.Close()
	name := filepath.ToSlash(filepath.Join("objects", digest[:2], digest))
	file, err := root.Open(name)
	if err != nil {
		return nil, "", fmt.Errorf("open immutable artifact: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > m.maxBytes || info.Mode().Perm()&0o222 != 0 {
		return nil, "", errors.New("artifact is not an immutable regular file within the merge byte limit")
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	content, err := io.ReadAll(io.LimitReader(file, m.maxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(content)) > m.maxBytes {
		return nil, "", errors.New("artifact exceeds the merge byte limit")
	}
	actual := sha256.Sum256(content)
	if hex.EncodeToString(actual[:]) != digest {
		return nil, "", errors.New("artifact content does not match its SHA-256 address")
	}
	return content, digest, nil
}

func hashProjectFile(root *os.Root, name string, maxBytes int64) (string, bool, error) {
	file, err := root.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("open current project file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > maxBytes {
		return "", false, errors.New("existing merge target is not a regular file within the merge byte limit")
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, io.LimitReader(file, maxBytes+1)); err != nil {
		return "", false, err
	}
	if info.Size() > maxBytes {
		return "", false, errors.New("existing merge target exceeds the merge byte limit")
	}
	return hex.EncodeToString(hasher.Sum(nil)), true, nil
}

func (m *ProjectMerger) lockTarget(ctx context.Context, _ string) (func(), error) {
	// Merge operations are owner-approved and infrequent. A single shared lock
	// avoids an unbounded per-path lock-file registry and serializes all API
	// instances that share the artifact volume.
	lockDirectory := filepath.Join(m.artifactRoot, "locks")
	if err := os.MkdirAll(lockDirectory, 0o700); err != nil {
		return nil, err
	}
	lockFile, err := os.OpenFile(filepath.Join(lockDirectory, "project-merge.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
				_ = lockFile.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			_ = lockFile.Close()
			return nil, fmt.Errorf("lock approved project merge: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = lockFile.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
