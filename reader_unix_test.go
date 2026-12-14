//go:build unix

package statusfeed

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadFileRefusesAFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r1.jsonl")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { _, err := ReadFile(path); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("a FIFO: %v, want ErrRefused", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ReadFile blocked on a FIFO")
	}
}

func TestReadFileRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	os.WriteFile(target, []byte(`{"type":"run","t":"2026-12-14T15:02:03.120Z","feed":"1.0","run":"r1","app":"x","pid":1}`+"\n"), 0o600)
	link := filepath.Join(dir, "r1.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	if _, err := ReadFile(link); !errors.Is(err, ErrRefused) {
		t.Errorf("a symlink: %v, want ErrRefused", err)
	}
}

func TestAliveRefusesAProcessThatHasEnded(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if Alive(cmd.Process.Pid, time.Now()) {
		t.Errorf("pid %d ended but reads alive", cmd.Process.Pid)
	}
}
