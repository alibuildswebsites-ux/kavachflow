package sandbox

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

var taskIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type WorkspaceConfig struct {
	Root              string
	ArtifactRoot      string
	MaxWorkspaceBytes int64
	MaxArtifactBytes  int64
	MaxArtifactFiles  int
}

type Workspace struct {
	TaskID string
	RunID  string
	Path   string
}

type ArtifactRef struct {
	ID     string `json:"id"`
	TaskID string `json:"task_id"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Path   string `json:"-"`
}

type WorkspaceManager struct {
	root              string
	artifactRoot      string
	maxWorkspaceBytes int64
	maxArtifactBytes  int64
	maxArtifactFiles  int
	mu                sync.Mutex
}

func NewWorkspaceManager(config WorkspaceConfig) (*WorkspaceManager, error) {
	if config.MaxWorkspaceBytes < 1 || config.MaxWorkspaceBytes > 1024*1024*1024 {
		return nil, errors.New("workspace byte limit must be between 1 byte and 1 GiB")
	}
	if config.MaxArtifactBytes < 1 || config.MaxArtifactBytes > 1024*1024*1024 {
		return nil, errors.New("artifact byte limit must be between 1 byte and 1 GiB")
	}
	if config.MaxArtifactFiles < 1 || config.MaxArtifactFiles > 1000 {
		return nil, errors.New("artifact file limit must be between 1 and 1000")
	}
	root, err := preparePrivateDirectory(config.Root)
	if err != nil {
		return nil, fmt.Errorf("workspace root: %w", err)
	}
	artifactRoot, err := preparePrivateDirectory(config.ArtifactRoot)
	if err != nil {
		return nil, fmt.Errorf("artifact root: %w", err)
	}
	if root == artifactRoot || withinRoot(root, artifactRoot) || withinRoot(artifactRoot, root) {
		return nil, errors.New("workspace and artifact roots must be separate directory trees")
	}
	return &WorkspaceManager{
		root: root, artifactRoot: artifactRoot, maxWorkspaceBytes: config.MaxWorkspaceBytes,
		maxArtifactBytes: config.MaxArtifactBytes, maxArtifactFiles: config.MaxArtifactFiles,
	}, nil
}

func preparePrivateDirectory(name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("directory path is required")
	}
	if err := os.MkdirAll(name, 0o700); err != nil {
		return "", err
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
	if err := os.Chmod(resolved, 0o700); err != nil {
		return "", err
	}
	return resolved, nil
}

func (m *WorkspaceManager) Root() string         { return m.root }
func (m *WorkspaceManager) ArtifactRoot() string { return m.artifactRoot }

func (m *WorkspaceManager) AcquireArtifactStoreLock(ctx context.Context) (func(), error) {
	return acquireArtifactStoreLock(ctx, m.artifactRoot)
}

// VerifyArtifact checks the content-addressed object before ownership metadata
// is committed. The caller must hold AcquireArtifactStoreLock across this
// check and metadata registration to exclude concurrent deletion.
func (m *WorkspaceManager) VerifyArtifact(ctx context.Context, artifact ArtifactRef) error {
	digest, err := parseArtifactID(artifact.ID)
	if err != nil || digest != artifact.SHA256 || artifact.Size < 0 || artifact.Size > m.maxArtifactBytes {
		return errors.New("sandbox artifact reference is invalid")
	}
	root, err := os.OpenRoot(m.artifactRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	relative := filepath.ToSlash(filepath.Join("objects", digest[:2], digest))
	file, err := root.Open(relative)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != artifact.Size || info.Mode().Perm()&0o222 != 0 {
		return errors.New("sandbox artifact object is missing, mutable or has an unexpected size")
	}
	hasher := sha256.New()
	written, err := io.Copy(hasher, io.LimitReader(&contextReader{ctx: ctx, reader: file}, m.maxArtifactBytes+1))
	if err != nil {
		return err
	}
	if written != artifact.Size || hex.EncodeToString(hasher.Sum(nil)) != digest {
		return errors.New("sandbox artifact content does not match its SHA-256 reference")
	}
	return ctx.Err()
}

func (m *WorkspaceManager) CreateWorkspace(taskID string) (Workspace, error) {
	if !taskIDPattern.MatchString(taskID) {
		return Workspace{}, errors.New("task ID contains unsupported characters")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Workspace{}, fmt.Errorf("create workspace identifier: %w", err)
	}
	runID := hex.EncodeToString(nonce[:])
	taskRoot := filepath.Join(m.root, taskID)
	if err := os.MkdirAll(taskRoot, 0o700); err != nil {
		return Workspace{}, err
	}
	path := filepath.Join(taskRoot, runID)
	if err := os.Mkdir(path, 0o700); err != nil {
		return Workspace{}, err
	}
	return Workspace{TaskID: taskID, RunID: runID, Path: path}, nil
}

func (m *WorkspaceManager) validateWorkspace(workspace Workspace) (string, error) {
	if !taskIDPattern.MatchString(workspace.TaskID) || !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(workspace.RunID) {
		return "", errors.New("workspace identity is invalid")
	}
	resolved, err := filepath.EvalSymlinks(workspace.Path)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	expected := filepath.Join(m.root, workspace.TaskID, workspace.RunID)
	if resolved != expected || !withinRoot(m.root, resolved) {
		return "", errors.New("workspace path is outside the configured root")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("workspace path is not a directory")
	}
	return resolved, nil
}

func (m *WorkspaceManager) RemoveWorkspace(workspace Workspace) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	resolved, err := m.validateWorkspace(workspace)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return os.RemoveAll(resolved)
}

// WriteWorkspaceFile writes an initial input file beneath one workspace and
// enforces the aggregate workspace byte budget before data reaches disk.
func (m *WorkspaceManager) WriteWorkspaceFile(ctx context.Context, workspace Workspace, name string, source io.Reader) error {
	if source == nil {
		return errors.New("workspace input is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	name, err := safeRelativeName(name)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	resolved, err := m.validateWorkspace(workspace)
	if err != nil {
		return err
	}
	used, err := directoryBytes(resolved)
	if err != nil {
		return err
	}
	remaining := m.maxWorkspaceBytes - used
	if remaining < 0 {
		return errors.New("workspace already exceeds its byte budget")
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return err
	}
	defer root.Close()
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create workspace input directory: %w", err)
		}
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(file, io.LimitReader(&contextReader{ctx: ctx, reader: source}, remaining+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || written > remaining {
		_ = root.Remove(name)
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		return errors.New("workspace byte budget exceeded")
	}
	return nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}

func directoryBytes(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 || (!entry.IsDir() && !entry.Type().IsRegular()) {
			return errors.New("workspace contains a symlink or special file")
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() < 0 || total > int64(^uint64(0)>>1)-info.Size() {
			return errors.New("workspace size overflow")
		}
		total += info.Size()
		return nil
	})
	return total, err
}

// WriteWorkspaceTar streams only regular files from a managed workspace. It is
// used to seed the container tmpfs without exposing a host bind mount.
func (m *WorkspaceManager) WriteWorkspaceTar(ctx context.Context, workspace Workspace, destination io.Writer) error {
	if destination == nil {
		return errors.New("workspace archive destination is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	resolved, err := m.validateWorkspace(workspace)
	if err != nil {
		return err
	}
	used, err := directoryBytes(resolved)
	if err != nil {
		return err
	}
	if used > m.maxWorkspaceBytes {
		return errors.New("workspace byte budget exceeded")
	}
	files := make([]string, 0)
	err = filepath.WalkDir(resolved, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return errors.New("workspace contains a symlink or special file")
		}
		if len(files) >= m.maxArtifactFiles {
			return errors.New("workspace file count exceeded")
		}
		relative, err := filepath.Rel(resolved, name)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if _, err := safeRelativeName(relative); err != nil {
			return err
		}
		files = append(files, relative)
		return nil
	})
	if err != nil {
		return err
	}

	root, err := os.OpenRoot(resolved)
	if err != nil {
		return err
	}
	defer root.Close()
	archive := tar.NewWriter(destination)
	for _, name := range files {
		if err := ctx.Err(); err != nil {
			_ = archive.Close()
			return err
		}
		file, err := root.Open(name)
		if err != nil {
			_ = archive.Close()
			return err
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			_ = file.Close()
			_ = archive.Close()
			if err != nil {
				return err
			}
			return errors.New("workspace input changed to a non-regular file")
		}
		header, err := tar.FileInfoHeader(info, "")
		if err == nil {
			header.Name = name
			header.Typeflag = tar.TypeReg
			header.Uid, header.Gid = 65532, 65532
			header.Uname, header.Gname = "", ""
			err = archive.WriteHeader(header)
		}
		if err == nil {
			_, err = io.CopyN(archive, &contextReader{ctx: ctx, reader: file}, info.Size())
		}
		closeErr := file.Close()
		if err != nil || closeErr != nil {
			_ = archive.Close()
			if err != nil {
				return err
			}
			return closeErr
		}
	}
	return archive.Close()
}

func (m *WorkspaceManager) ExportTar(ctx context.Context, taskID string, source io.Reader) ([]ArtifactRef, error) {
	if !taskIDPattern.MatchString(taskID) || source == nil {
		return nil, errors.New("valid task ID and artifact archive are required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	staging, err := os.MkdirTemp(m.artifactRoot, ".staging-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)

	reader := tar.NewReader(&contextReader{ctx: ctx, reader: source})
	staged := make([]stagedArtifact, 0)
	names := make(map[string]struct{})
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read sandbox artifact archive: %w", err)
		}
		if header.Typeflag == tar.TypeDir {
			if header.Name != "./" && header.Name != "." {
				if _, err := safeRelativeName(header.Name); err != nil {
					return nil, err
				}
			}
			continue
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
			return nil, fmt.Errorf("sandbox artifact %q has an unsupported file type", header.Name)
		}
		name, err := safeRelativeName(header.Name)
		if err != nil {
			return nil, err
		}
		if _, duplicate := names[name]; duplicate {
			return nil, fmt.Errorf("sandbox artifact archive repeats path %q", name)
		}
		names[name] = struct{}{}
		if header.Size < 0 || header.Size > m.maxArtifactBytes || total > m.maxArtifactBytes-header.Size || header.Size > m.maxWorkspaceBytes || total > m.maxWorkspaceBytes-header.Size {
			return nil, errors.New("sandbox workspace or artifact byte budget exceeded")
		}
		if len(staged) >= m.maxArtifactFiles {
			return nil, errors.New("sandbox artifact file count exceeded")
		}
		stagePath := filepath.Join(staging, fmt.Sprintf("%06d", len(staged)))
		file, err := os.OpenFile(stagePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		hasher := sha256.New()
		written, copyErr := io.CopyN(io.MultiWriter(file, hasher), reader, header.Size)
		closeErr := file.Close()
		if copyErr != nil || closeErr != nil || written != header.Size {
			if copyErr != nil {
				return nil, fmt.Errorf("read sandbox artifact %q: %w", name, copyErr)
			}
			if closeErr != nil {
				return nil, closeErr
			}
			return nil, fmt.Errorf("sandbox artifact %q was truncated", name)
		}
		if err := os.Chmod(stagePath, 0o400); err != nil {
			return nil, err
		}
		staged = append(staged, stagedArtifact{name: name, path: stagePath, size: written, hash: hex.EncodeToString(hasher.Sum(nil))})
		total += written
	}

	refs := make([]ArtifactRef, 0, len(staged))
	releaseArtifactLock, err := m.AcquireArtifactStoreLock(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseArtifactLock()
	for _, item := range staged {
		directory := filepath.Join(m.artifactRoot, "objects", item.hash[:2])
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return nil, err
		}
		destination := filepath.Join(directory, item.hash)
		if err := os.Link(item.path, destination); err != nil {
			if !errors.Is(err, fs.ErrExist) {
				return nil, fmt.Errorf("publish immutable artifact: %w", err)
			}
			if err := verifyArtifact(destination, item.hash, item.size); err != nil {
				return nil, err
			}
		}
		refs = append(refs, ArtifactRef{ID: "sha256:" + item.hash, TaskID: taskID, Name: item.name, SHA256: item.hash, Size: item.size, Path: destination})
	}
	return refs, nil
}

type stagedArtifact struct {
	name string
	path string
	size int64
	hash string
}

func verifyArtifact(name, expectedHash string, expectedSize int64) error {
	info, err := os.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != expectedSize || info.Mode().Perm()&0o222 != 0 {
		return errors.New("existing content-addressed artifact is not immutable or has an unexpected size")
	}
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return err
	}
	if hex.EncodeToString(hasher.Sum(nil)) != expectedHash {
		return errors.New("existing content-addressed artifact hash mismatch")
	}
	return nil
}

func safeRelativeName(name string) (string, error) {
	name = strings.TrimPrefix(name, "./")
	if !fs.ValidPath(name) || path.IsAbs(name) || name == "." || strings.Contains(name, "\\") {
		return "", errors.New("sandbox artifact path is not a safe relative path")
	}
	return name, nil
}
