// Package attachments keeps the files a person attaches to a task or to a
// plan's conversation: pasted or dropped screenshots, long pasted text,
// logs, PDFs. An upload lands in staging first (the New task form uploads
// before its issue exists) and is claimed into its issue when the request
// that names it is accepted. Claimed files belong to the issue: the
// planner and every worker run of the issue get copies in their working
// directory (WorktreeDir), and the prompt names them.
//
// The files are local runtime state under .itervox/runtime/attachments/
// (ignored by git with the rest of runtime/): never a tracker write, never
// orchestrator State. A Store is safe for concurrent use within the
// process.
package attachments

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/atomicfs"
)

// WorktreeDir is where a run's working directory gets the issue's files,
// relative to it.
const WorktreeDir = ".itervox/attachments"

// Bounds.
const (
	// MaxBytes is the largest file one upload may be.
	MaxBytes = 10 << 20
	// MaxIssueFiles and MaxIssueBytes bound what one issue holds.
	MaxIssueFiles = 40
	MaxIssueBytes = 100 << 20
	// MaxStaged bounds the uploads waiting to be claimed.
	MaxStaged = 200
	// StagingTTL is how long an unclaimed upload is kept.
	StagingTTL = 24 * time.Hour
	// MaxPerRequest bounds the attachments one request may name.
	MaxPerRequest = 20
	maxNameBytes  = 120
)

// The types an attachment can have. Text is any valid UTF-8 text (code,
// logs, Markdown, JSON, an HTML or SVG source): it is kept and served as
// plain text, never rendered.
const (
	TypePNG  = "image/png"
	TypeJPEG = "image/jpeg"
	TypeGIF  = "image/gif"
	TypeWebP = "image/webp"
	TypePDF  = "application/pdf"
	TypeText = "text/plain"
)

// Errors.
var (
	ErrTooLarge          = fmt.Errorf("attachments: a file can be at most %d MiB", MaxBytes>>20)
	ErrEmpty             = errors.New("attachments: the file is empty")
	ErrType              = errors.New("attachments: only images (PNG, JPEG, GIF, WebP), PDFs and UTF-8 text can be attached")
	ErrUnknown           = errors.New("attachments: no such upload (it expired or was removed): attach the file again")
	ErrIssueFull         = fmt.Errorf("attachments: an issue holds at most %d files and %d MiB", MaxIssueFiles, MaxIssueBytes>>20)
	ErrStagingFull       = errors.New("attachments: too many uploads are waiting; send or remove some first")
	ErrTooMany           = fmt.Errorf("attachments: a request names at most %d attachments", MaxPerRequest)
	ErrInvalidIdentifier = errors.New("attachments: invalid issue identifier")
	ErrInvalidID         = errors.New("attachments: invalid attachment id")
)

// Attachment is one file.
type Attachment struct {
	ID string `json:"id"`
	// Name is the file's name as uploaded, cleaned.
	Name string `json:"name"`
	// File is its file name in the issue's directory and in a run's
	// WorktreeDir: Name, made unique within the issue. Empty while staged.
	File      string    `json:"file,omitempty"`
	Type      string    `json:"type"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"createdAt"`
}

// IsImage reports whether a is an image.
func (a Attachment) IsImage() bool { return strings.HasPrefix(a.Type, "image/") }

// Describe is "screenshot.png (image/png, 340 KB)".
func (a Attachment) Describe() string {
	return fmt.Sprintf("%s (%s, %s)", a.Name, a.Type, HumanSize(a.Size))
}

// HumanSize is "340 KB", "2.1 MB", "512 bytes".
func HumanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
	case n >= 1<<10:
		return strconv.FormatInt((n+512)>>10, 10) + " KB"
	}
	return strconv.FormatInt(n, 10) + " bytes"
}

// File is a claimed attachment and its path on disk.
type File struct {
	Attachment
	Path string
}

// Store keeps the attachments under its directory:
// staging/<id>.bin and <id>.json for uploads, issues/<identifier>/ for
// claimed files with their index.json.
type Store struct {
	dir string
	mu  sync.Mutex
	now func() time.Time
}

// NewStore returns the store under dir.
func NewStore(dir string) *Store { return &Store{dir: dir, now: time.Now} }

// DirFor is the store directory of the project whose WORKFLOW.md is at
// workflowPath.
func DirFor(workflowPath string) string {
	return filepath.Join(filepath.Dir(workflowPath), ".itervox", "runtime", "attachments")
}

// Dir is the store's directory.
func (s *Store) Dir() string { return s.dir }

var (
	idRE         = regexp.MustCompile(`^[0-9a-f]{16}$`)
	identifierRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	// githubIdentifierRE is the GitHub tracker's "#12".
	githubIdentifierRE = regexp.MustCompile(`^#[0-9]{1,18}$`)
)

// ValidID reports whether id is an attachment id.
func ValidID(id string) bool { return idRE.MatchString(id) }

// validIdentifier is issueplan.ValidIdentifier's rule (a tracker
// identifier, or GitHub's "#12"), safe as a directory name; kept here so
// this leaf package imports nothing of the planner.
func validIdentifier(id string) bool {
	return githubIdentifierRE.MatchString(id) || (identifierRE.MatchString(id) && !strings.Contains(id, ".."))
}

func (s *Store) stagingDir() string { return filepath.Join(s.dir, "staging") }

func (s *Store) issueDir(identifier string) (string, error) {
	if !validIdentifier(identifier) {
		return "", ErrInvalidIdentifier
	}
	return filepath.Join(s.dir, "issues", identifier), nil
}

// detectType names data's type, or ErrType.
func detectType(data []byte) (string, error) {
	ct := http.DetectContentType(data)
	base, _, _ := strings.Cut(ct, ";")
	switch base {
	case TypePNG, TypeJPEG, TypeGIF, TypeWebP, TypePDF:
		return base, nil
	}
	if strings.HasPrefix(base, "text/") && utf8.Valid(data) && !bytes.Contains(data, []byte{0}) {
		return TypeText, nil
	}
	return "", ErrType
}

// extFor is the extension a file of typ should end in; "" when any will do.
func extFor(typ string) []string {
	switch typ {
	case TypePNG:
		return []string{".png"}
	case TypeJPEG:
		return []string{".jpg", ".jpeg"}
	case TypeGIF:
		return []string{".gif"}
	case TypeWebP:
		return []string{".webp"}
	case TypePDF:
		return []string{".pdf"}
	}
	return nil
}

// cleanName keeps a file name's base, without control characters, path
// separators or a leading dot, cut to maxNameBytes, with an extension that
// matches its type; "attachment<ext>" when nothing is left.
func cleanName(name, typ string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case unicode.IsSpace(r):
			b.WriteRune(' ')
		case unicode.IsControl(r), r == ':', r == '*', r == '?', r == '"', r == '<', r == '>', r == '|':
		default:
			b.WriteRune(r)
		}
	}
	name = strings.TrimLeft(strings.Join(strings.Fields(b.String()), " "), ".")
	if name == "" {
		name = "attachment"
	}
	exts := extFor(typ)
	ext := strings.ToLower(filepath.Ext(name))
	switch {
	case len(exts) > 0 && !slices.Contains(exts, ext):
		name += exts[0]
	case typ == TypeText && (ext == "" || binaryExt[ext]):
		// Text named like an image or a PDF would be opened as one.
		name += ".txt"
	}
	if len(name) > maxNameBytes {
		ext := filepath.Ext(name)
		if len(ext) > 16 {
			ext = ""
		}
		stem := strings.TrimSuffix(name, ext)
		cut := maxNameBytes - len(ext)
		for cut > 0 && !utf8.RuneStart(stem[cut]) {
			cut--
		}
		name = strings.TrimSpace(stem[:cut]) + ext
	}
	return name
}

// binaryExt are the extensions of the binary types.
var binaryExt = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".pdf": true}

func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Stage keeps an upload until a request claims it, after checking its
// size and type (from its bytes, never from what the client declared).
// It sweeps expired uploads first.
func (s *Store) Stage(name string, r io.Reader) (Attachment, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return Attachment{}, fmt.Errorf("attachments: read upload: %w", err)
	}
	switch {
	case len(data) > MaxBytes:
		return Attachment{}, ErrTooLarge
	case len(data) == 0:
		return Attachment{}, ErrEmpty
	}
	typ, err := detectType(data)
	if err != nil {
		return Attachment{}, err
	}
	id, err := newID()
	if err != nil {
		return Attachment{}, fmt.Errorf("attachments: id: %w", err)
	}
	sum := sha256.Sum256(data)
	a := Attachment{ID: id, Name: cleanName(name, typ), Type: typ, Size: int64(len(data)),
		SHA256: hex.EncodeToString(sum[:]), CreatedAt: s.now().UTC()}

	s.mu.Lock()
	defer s.mu.Unlock()
	if n := s.sweepStagingLocked(); n >= MaxStaged {
		return Attachment{}, ErrStagingFull
	}
	dir := s.stagingDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Attachment{}, fmt.Errorf("attachments: create staging dir: %w", err)
	}
	if err := atomicfs.WriteFile(filepath.Join(dir, id+".bin"), data, 0o600); err != nil {
		return Attachment{}, fmt.Errorf("attachments: write upload: %w", err)
	}
	meta, _ := json.Marshal(a)
	if err := atomicfs.WriteFile(filepath.Join(dir, id+".json"), meta, 0o600); err != nil {
		_ = os.Remove(filepath.Join(dir, id+".bin"))
		return Attachment{}, fmt.Errorf("attachments: write upload: %w", err)
	}
	return a, nil
}

// sweepStagingLocked removes uploads older than StagingTTL (and halves of
// an upload whose other half is gone) and returns how many are left.
func (s *Store) sweepStagingLocked() int {
	entries, err := os.ReadDir(s.stagingDir())
	if err != nil {
		return 0
	}
	cutoff := s.now().Add(-StagingTTL)
	have := map[string]int{}
	for _, e := range entries {
		id, ext, _ := strings.Cut(e.Name(), ".")
		if !ValidID(id) || (ext != "bin" && ext != "json") {
			continue
		}
		p := filepath.Join(s.stagingDir(), e.Name())
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(p)
			continue
		}
		have[id]++
	}
	left := 0
	for id, n := range have {
		if n == 2 {
			left++
			continue
		}
		_ = os.Remove(filepath.Join(s.stagingDir(), id+".bin"))
		_ = os.Remove(filepath.Join(s.stagingDir(), id+".json"))
	}
	return left
}

// SweepStaging removes the expired uploads.
func (s *Store) SweepStaging() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepStagingLocked()
}

func (s *Store) staged(id string) (Attachment, error) {
	data, err := os.ReadFile(filepath.Join(s.stagingDir(), id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return Attachment{}, ErrUnknown
	}
	if err != nil {
		return Attachment{}, fmt.Errorf("attachments: read upload: %w", err)
	}
	var a Attachment
	if err := json.Unmarshal(data, &a); err != nil || a.ID != id {
		return Attachment{}, ErrUnknown
	}
	if _, err := os.Stat(filepath.Join(s.stagingDir(), id+".bin")); err != nil {
		return Attachment{}, ErrUnknown
	}
	return a, nil
}

// Staged returns an upload waiting to be claimed.
func (s *Store) Staged(id string) (Attachment, error) {
	if !ValidID(id) {
		return Attachment{}, ErrInvalidID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.staged(id)
}

// CheckStaged reports the first id in ids that is not a waiting upload (or
// already claimed into identifier), so a request can be refused before it
// changes anything.
func (s *Store) CheckStaged(identifier string, ids []string) error {
	if len(ids) > MaxPerRequest {
		return ErrTooMany
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	index, _ := s.loadIndexLocked(identifier)
	for _, id := range ids {
		if !ValidID(id) {
			return ErrInvalidID
		}
		if slices.ContainsFunc(index, func(a Attachment) bool { return a.ID == id }) {
			continue
		}
		if _, err := s.staged(id); err != nil {
			return err
		}
	}
	return nil
}

// Discard removes a waiting upload; an unknown one is not an error.
func (s *Store) Discard(id string) error {
	if !ValidID(id) {
		return ErrInvalidID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ext := range []string{".bin", ".json"} {
		if err := os.Remove(filepath.Join(s.stagingDir(), id+ext)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("attachments: remove upload: %w", err)
		}
	}
	return nil
}

func (s *Store) loadIndexLocked(identifier string) ([]Attachment, error) {
	dir, err := s.issueDir(identifier)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("attachments: read index: %w", err)
	}
	var list []Attachment
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("attachments: parse index of %s: %w", identifier, err)
	}
	return list, nil
}

// uniqueFile returns name, or name with "-2", "-3"… before its extension,
// whichever no attachment of the issue uses.
func uniqueFile(name string, taken map[string]bool) string {
	if !taken[strings.ToLower(name)] && name != "index.json" {
		return name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for n := 2; ; n++ {
		c := stem + "-" + strconv.Itoa(n) + ext
		if !taken[strings.ToLower(c)] {
			return c
		}
	}
}

// Claim moves the uploads ids into identifier's attachments and returns
// them in order. An id already claimed into identifier is returned as it
// is (a retried request); an unknown one refuses the whole claim before
// anything moves.
func (s *Store) Claim(identifier string, ids []string) ([]Attachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > MaxPerRequest {
		return nil, ErrTooMany
	}
	dir, err := s.issueDir(identifier)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	index, err := s.loadIndexLocked(identifier)
	if err != nil {
		return nil, err
	}
	byID := map[string]Attachment{}
	taken := map[string]bool{}
	var total int64
	for _, a := range index {
		byID[a.ID] = a
		taken[strings.ToLower(a.File)] = true
		total += a.Size
	}
	var out []Attachment
	var moving []Attachment
	seen := map[string]bool{}
	for _, id := range ids {
		if !ValidID(id) {
			return nil, ErrInvalidID
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if a, ok := byID[id]; ok {
			out = append(out, a)
			continue
		}
		a, err := s.staged(id)
		if err != nil {
			return nil, err
		}
		total += a.Size
		if len(index)+len(moving)+1 > MaxIssueFiles || total > MaxIssueBytes {
			return nil, ErrIssueFull
		}
		a.File = uniqueFile(a.Name, taken)
		taken[strings.ToLower(a.File)] = true
		moving = append(moving, a)
		out = append(out, a)
	}
	if len(moving) == 0 {
		return out, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("attachments: create issue dir: %w", err)
	}
	var moved []Attachment
	for _, a := range moving {
		if err := os.Rename(filepath.Join(s.stagingDir(), a.ID+".bin"), filepath.Join(dir, a.File)); err != nil {
			// Put back what already moved, so the uploads stay claimable.
			for _, m := range moved {
				_ = os.Rename(filepath.Join(dir, m.File), filepath.Join(s.stagingDir(), m.ID+".bin"))
			}
			return nil, fmt.Errorf("attachments: claim %s: %w", a.Name, err)
		}
		moved = append(moved, a)
	}
	index = append(index, moving...)
	data, _ := json.MarshalIndent(index, "", "  ")
	if err := atomicfs.WriteFile(filepath.Join(dir, "index.json"), append(data, '\n'), 0o600); err != nil {
		for _, m := range moved {
			_ = os.Rename(filepath.Join(dir, m.File), filepath.Join(s.stagingDir(), m.ID+".bin"))
		}
		return nil, fmt.Errorf("attachments: write index: %w", err)
	}
	for _, a := range moving {
		_ = os.Remove(filepath.Join(s.stagingDir(), a.ID+".json"))
	}
	return out, nil
}

// List returns identifier's attachments in the order they were claimed.
func (s *Store) List(identifier string) ([]Attachment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadIndexLocked(identifier)
}

// Files returns identifier's attachments with their paths on disk.
func (s *Store) Files(identifier string) ([]File, error) {
	dir, err := s.issueDir(identifier)
	if err != nil {
		return nil, err
	}
	list, err := s.List(identifier)
	if err != nil {
		return nil, err
	}
	out := make([]File, 0, len(list))
	for _, a := range list {
		out = append(out, File{Attachment: a, Path: filepath.Join(dir, a.File)})
	}
	return out, nil
}

// Get returns one of identifier's attachments and its path on disk.
func (s *Store) Get(identifier, id string) (File, error) {
	if !ValidID(id) {
		return File{}, ErrInvalidID
	}
	files, err := s.Files(identifier)
	if err != nil {
		return File{}, err
	}
	for _, f := range files {
		if f.ID == id {
			return f, nil
		}
	}
	return File{}, ErrUnknown
}

// Read returns one of identifier's files, checked against the size and
// hash its index recorded, so a file changed on disk is not handed on.
func (s *Store) Read(f File) ([]byte, error) {
	fh, err := os.Open(f.Path)
	if err != nil {
		return nil, fmt.Errorf("attachments: open %s: %w", f.File, err)
	}
	defer func() { _ = fh.Close() }()
	data, err := io.ReadAll(io.LimitReader(fh, MaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("attachments: read %s: %w", f.File, err)
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != f.Size || hex.EncodeToString(sum[:]) != f.SHA256 {
		return nil, fmt.Errorf("attachments: %s changed on disk since it was attached", f.File)
	}
	return data, nil
}

// Deliver copies files into dir's WorktreeDir through an os.Root opened on
// dir: a WorktreeDir (or .itervox) someone pointed elsewhere with a
// symlink is refused, never written through, and a symlink at a file's
// path is replaced. A regular file already there with the recorded size is
// left as it is. It returns the paths delivered, relative to dir and
// slash-separated; on an error, the ones delivered before it.
func (s *Store) Deliver(dir string, files []File) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("attachments: open %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()
	var out []string
	for _, f := range files {
		rel := WorktreeDir + "/" + f.File
		if info, err := root.Lstat(rel); err == nil && info.Mode().IsRegular() && info.Size() == f.Size {
			out = append(out, rel)
			continue
		}
		data, err := s.Read(f)
		if err != nil {
			return out, err
		}
		if err := atomicfs.WriteFileInRoot(root, rel, data, 0o644); err != nil {
			return out, fmt.Errorf("attachments: deliver %s: %w", f.File, err)
		}
		out = append(out, rel)
	}
	return out, nil
}
