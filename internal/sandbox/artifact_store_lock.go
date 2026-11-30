package sandbox

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// acquireArtifactStoreLock serializes object publication/registration and
// deletion across API and worker processes sharing the owner-managed store.
func acquireArtifactStoreLock(ctx context.Context, rootPath string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.MkdirAll(".kavachflow-locks", 0o700); err != nil {
		return nil, err
	}
	directory, err := root.Stat(".kavachflow-locks")
	if err != nil || !directory.IsDir() || directory.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("artifact store lock directory must be private")
	}
	file, err := root.OpenFile(".kavachflow-locks/artifact-store.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		_ = file.Close()
		return nil, errors.New("artifact store lock must be a private regular file")
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			var once sync.Once
			return func() {
				once.Do(func() {
					_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
					_ = file.Close()
				})
			}, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			_ = file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}
