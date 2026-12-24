package atomicfs

import (
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"os"
	"path"
)

// WriteFileInRoot replaces rel (slash-separated) under root with data,
// creating rel's folders: data goes to a temporary file in rel's folder,
// synced, then renamed over rel. Everything goes through root, so a folder
// that leads outside it (a symlink, `..`) is an error, and whatever is at
// rel (a symlink, a FIFO) is replaced, never written through; a directory
// at rel is an error. For folders someone else can write into, such as an
// agent's worktree.
func WriteFileInRoot(root *os.Root, rel string, data []byte, perm fs.FileMode) (err error) {
	dir := path.Dir(rel)
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := path.Join(dir, "."+path.Base(rel)+".tmp-"+hex.EncodeToString(suffix[:]))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = root.Remove(tmp)
		}
	}()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(perm)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, rel)
}
