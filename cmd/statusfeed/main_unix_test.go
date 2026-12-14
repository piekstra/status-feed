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
	feed := func(id string) string {
		return `{"type":"run","t":"2026-12-14T15:00:00.000Z","feed":"1.0","run":"` + id + `","app":"x","pid":1}` + "\n" +
			`{"type":"end","t":"2026-12-14T15:01:00.000Z","exit":0,"state":"done","msg":"ok"}` + "\n"
	}
	os.WriteFile(filepath.Join(dir, "good.jsonl"), []byte(feed("good")), 0o600)
	evil := "bad\x1b]0;owned\x07.jsonl"
	os.WriteFile(filepath.Join(dir, evil), []byte(feed("bad")), 0o000)
	// The target's run id is the link's name, so only refusing links keeps
	// it out.
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "link.jsonl"), []byte(feed("link")), 0o600)
	os.Symlink(filepath.Join(outside, "link.jsonl"), filepath.Join(dir, "link.jsonl"))

	var out, errOut bytes.Buffer
	if code := run([]string{"show", dir}, &out, &errOut, statusfeed.Alive, testNow); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if strings.Count(out.String(), "good | x | ended") != 1 || strings.Contains(out.String(), "link |") {
		t.Errorf("stdout:\n%s", out.String())
	}
	if strings.ContainsRune(errOut.String(), 0x1b) || !strings.Contains(errOut.String(), `\x1b`) || !strings.Contains(errOut.String(), "permission denied") {
		t.Errorf("the unreadable file is skipped with its name escaped:\n%q", errOut.String())
	}
	// The directory listing keeps only regular files, so the link never
	// reaches the open there; named on its own, the open refuses it.
	out.Reset()
	errOut.Reset()
	if code := run([]string{"show", filepath.Join(dir, "link.jsonl")}, &out, &errOut, statusfeed.Alive, testNow); code != 1 || !strings.Contains(errOut.String(), "symbolic link") {
		t.Errorf("a symlink named on its own: exit %d, stderr %q", code, errOut.String())
	}
}
