package atomicfs

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWriteFileInRootStaysInsideTheRoot(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := WriteFileInRoot(root, "a/b/c.txt", []byte("one"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := WriteFileInRoot(root, "a/b/c.txt", []byte("two"), 0o644); err != nil {
		t.Fatalf("replace: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "a", "b", "c.txt"))
	if err != nil || string(got) != "two" {
		t.Fatalf("content = %q, %v; want two", got, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "a", "b")); len(entries) != 1 {
		t.Fatalf("a temporary file was left behind: %v", entries)
	}
	if err := WriteFileInRoot(root, "../escape.txt", []byte("x"), 0o644); err == nil {
		t.Fatal("a path out of the root was written")
	}
	if runtime.GOOS == "windows" {
		return
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileInRoot(root, "link/x.txt", []byte("x"), 0o644); err == nil {
		t.Fatal("a folder symlinked out of the root was written through")
	}
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "file")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileInRoot(root, "file", []byte("new"), 0o644); err != nil {
		t.Fatalf("replace a symlink: %v", err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Fatalf("the symlink's target was written: %q", got)
	}
}
