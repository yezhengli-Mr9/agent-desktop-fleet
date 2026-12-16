package fleet

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func (m *Manager) lockTemplate(ctx context.Context) (func(), error) {
	if m.TemplateLockPath == "" {
		m.mu.Lock()
		return m.mu.Unlock, nil
	}
	file, err := acquireTemplateLock(ctx, m.TemplateLockPath)
	if err != nil {
		return nil, fmt.Errorf("lock desktop template: %w", err)
	}
	return func() {
		if err := file.Close(); err != nil {
			m.logf(ctx, "release desktop template lock: %v", err)
		}
	}, nil
}

func acquireTemplateLock(ctx context.Context, path string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Keep the lock file: removing it could let two waiters lock different files.
	// The OS releases the lock on close or process exit.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			_ = file.Close()
			return nil, err
		}
		locked, err := tryTemplateLock(file)
		if err != nil {
			_ = file.Close()
			return nil, err
		}
		if locked {
			return file, nil
		}
		if err := sleepCtx(ctx, 100*time.Millisecond); err != nil {
			_ = file.Close()
			return nil, err
		}
	}
}
