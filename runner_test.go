package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// rish puts output on stdout or stderr at random, so execRunner must read
// both, in order, for it (and keep stderr apart for everything else).
func TestRishOutputMerged(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	script := "#!" + sh + "\necho one\necho two >&2\necho three\n"
	for _, name := range []string{"rish", "other"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	out, err := execRunner{}.Run(context.Background(), 5*time.Second, filepath.Join(dir, "rish"))
	if err != nil || string(out) != "one\ntwo\nthree\n" {
		t.Fatalf("rish: %q %v", out, err)
	}
	out, err = execRunner{}.Run(context.Background(), 5*time.Second, filepath.Join(dir, "other"))
	if err != nil || string(out) != "one\nthree\n" {
		t.Fatalf("other: %q %v", out, err)
	}
}

func TestLastLine(t *testing.T) {
	if lastLine("a\n0\n\n") != "0" || lastLine("") != "" {
		t.Fatal("lastLine")
	}
}
