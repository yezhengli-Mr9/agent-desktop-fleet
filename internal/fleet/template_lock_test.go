package fleet

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestTemplateLockReleasedOnProcessExit(t *testing.T) {
	if path := os.Getenv("ADF_TEST_TEMPLATE_LOCK"); path != "" {
		lock, err := acquireTemplateLock(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if _, err := os.Stdout.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}

	path := filepath.Join(t.TempDir(), "template.lock")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, bin, "-test.run=^TestTemplateLockReleasedOnProcessExit$")
	child.Env = append(os.Environ(), "ADF_TEST_TEMPLATE_LOCK="+path)
	child.Stderr = os.Stderr
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	var ready [1]byte
	if _, err := io.ReadFull(stdout, ready[:]); err != nil || ready[0] != 1 {
		t.Fatalf("child did not acquire the lock: %v", err)
	}

	waitCtx, stopWaiting := context.WithTimeout(ctx, 25*time.Millisecond)
	lock, err := acquireTemplateLock(waitCtx, path)
	stopWaiting()
	if lock != nil {
		lock.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock owned by another process: want deadline exceeded, got %v", err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("expected the lock owner to have been killed")
	}
	lock, err = acquireTemplateLock(ctx, path)
	if err != nil {
		t.Fatalf("lock remained held after owner exited: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
}
