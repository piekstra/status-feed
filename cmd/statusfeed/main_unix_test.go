//go:build unix

package main

import (
	"bytes"
	statusfeed "github.com/piekstra/status-feed"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShowSkipsBadFilesAndEscapesTheirNames(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode 000 file")
	}
	dir := t.TempDir()
	good := `{"type":"run","t":"2026-12-14T15:00:00.000Z","feed":"1.0","run":"good","app":"x","pid":1}` + "\n" +
		`{"type":"end","t":"2026-12-14T15:01:00.000Z","exit":0,"state":"done","msg":"ok"}` + "\n"
	os.WriteFile(filepath.Join(dir, "good.jsonl"), []byte(good), 0o600)
	evil := "bad\x1b]0;owned\x07.jsonl"
	os.WriteFile(filepath.Join(dir, evil), []byte(good), 0o000)
	os.Symlink(filepath.Join(dir, "good.jsonl"), filepath.Join(dir, "link.jsonl"))

	var out, errOut bytes.Buffer
	if code := run([]string{"show", dir}, &out, &errOut, statusfeed.Alive); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "good | x | ended") {
		t.Errorf("the good run is still shown:\n%s", out.String())
	}
	if strings.ContainsRune(errOut.String(), 0x1b) || !strings.Contains(errOut.String(), `\x1b`) {
		t.Errorf("the bad name is escaped:\n%q", errOut.String())
	}
}
