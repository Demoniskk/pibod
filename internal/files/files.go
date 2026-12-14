// Package files is the sandboxed file browser. Every operation goes through os.Root, which
// refuses paths (including symlinks) that resolve outside the configured data roots.
// shortcut: os.Root also refuses symlinks with absolute targets, even ones pointing inside the
// root; they show as broken. Relative symlinks work. Revisit if users rely on absolute links.
package files

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrOutside  = errors.New("path is outside the allowed folders")
	ErrBadName  = errors.New("invalid name")
	ErrIsRoot   = errors.New("refusing to change a data root itself")
	ErrExists   = errors.New("a file or folder with that name already exists")
	ErrTooLarge = errors.New("file is too large to edit here")
	ErrNotText  = errors.New("not a text file")
)

const MaxEdit = 1 << 20 // 1 MiB

type FS struct{ Roots []string } // slash-separated absolute paths, e.g. /mnt/data

// resolve maps an absolute UI path to an opened root and a path relative to it.
func (f *FS) resolve(p string) (*os.Root, string, error) {
	// Relative or ../ paths never match a root prefix after Clean; os.Root catches symlink escapes.
	p = path.Clean(filepath.ToSlash(p))
	for _, r := range f.Roots {
		r = path.Clean(filepath.ToSlash(r))
		rel := ""
		switch {
		case p == r:
			rel = "."
		case strings.HasPrefix(p, r+"/"):
			rel = p[len(r)+1:]
		default:
			continue
		}
		root, err := os.OpenRoot(r)
		if err != nil {
			return nil, "", err
		}
		return root, filepath.FromSlash(rel), nil
	}
	return nil, "", ErrOutside
}

func validName(n string) bool {
	return n != "" && n != "." && n != ".." && len(n) <= 255 && !strings.ContainsAny(n, "/\\\x00")
}

type Entry struct {
	Name    string    `json:"name"`
	Dir     bool      `json:"dir"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mtime"`
	Symlink bool      `json:"symlink,omitempty"`
	Broken  bool      `json:"broken,omitempty"` // symlink that points nowhere or outside the root
}

func (f *FS) List(p string) ([]Entry, error) {
	root, rel, err := f.resolve(p)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	d, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	des, err := d.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(des))
	for _, de := range des {
		e := Entry{Name: de.Name(), Dir: de.IsDir()}
		if de.Type()&fs.ModeSymlink != 0 {
			e.Symlink = true
			// Stat through the root: a link escaping the sandbox shows as broken.
			if info, err := root.Stat(filepath.Join(rel, de.Name())); err == nil {
				e.Dir, e.Size, e.ModTime = info.IsDir(), info.Size(), info.ModTime()
			} else {
				e.Broken = true
			}
		} else if info, err := de.Info(); err == nil {
			e.Size, e.ModTime = info.Size(), info.ModTime()
		}
		if e.Dir {
			e.Size = 0
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b Entry) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}

// Open returns a readable regular file; the caller closes the root via the returned func.
func (f *FS) Open(p string) (*os.File, fs.FileInfo, func(), error) {
	root, rel, err := f.resolve(p)
	if err != nil {
		return nil, nil, nil, err
	}
	file, err := root.Open(rel)
	if err != nil {
		root.Close()
		return nil, nil, nil, err
	}
	info, err := file.Stat()
	if err == nil && info.IsDir() {
		err = errors.New("is a folder")
	}
	if err != nil {
		file.Close()
		root.Close()
		return nil, nil, nil, err
	}
	return file, info, func() { file.Close(); root.Close() }, nil
}

// Upload streams r into dir/name via a temp file, so a broken upload never leaves a partial file.
func (f *FS) Upload(dir, name string, r io.Reader, overwrite bool) (int64, error) {
	if !validName(name) {
		return 0, ErrBadName
	}
	root, rel, err := f.resolve(dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	target := filepath.Join(rel, name)
	if _, err := root.Lstat(target); err == nil && !overwrite {
		return 0, ErrExists
	}
	tmp := filepath.Join(rel, fmt.Sprintf(".pibod-upload-%d-%s", time.Now().UnixNano(), name))
	if len(filepath.Base(tmp)) > 255 {
		tmp = filepath.Join(rel, fmt.Sprintf(".pibod-upload-%d", time.Now().UnixNano()))
	}
	out, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o664)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, r)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, target)
	}
	if err != nil {
		root.Remove(tmp)
		return n, err
	}
	return n, nil
}

func (f *FS) Mkdir(dir, name string) error {
	if !validName(name) {
		return ErrBadName
	}
	root, rel, err := f.resolve(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Mkdir(filepath.Join(rel, name), 0o775)
}

// Rename renames p within its folder.
func (f *FS) Rename(p, name string) error {
	if !validName(name) {
		return ErrBadName
	}
	root, rel, err := f.resolve(p)
	if err != nil {
		return err
	}
	defer root.Close()
	if rel == "." {
		return ErrIsRoot
	}
	target := filepath.Join(filepath.Dir(rel), name)
	if _, err := root.Lstat(target); err == nil {
		return ErrExists
	}
	return root.Rename(rel, target)
}

// Move moves p into destDir (same data root only).
func (f *FS) Move(p, destDir string) error {
	root, rel, err := f.resolve(p)
	if err != nil {
		return err
	}
	defer root.Close()
	droot, drel, err := f.resolve(destDir)
	if err != nil {
		return err
	}
	defer droot.Close()
	if root.Name() != droot.Name() {
		// shortcut: no cross-disk moves (would need copy + delete); add if several data roots are used.
		return errors.New("moving between different data disks is not supported")
	}
	if rel == "." {
		return ErrIsRoot
	}
	if drel == rel || strings.HasPrefix(drel, rel+string(filepath.Separator)) {
		return errors.New("can't move a folder into itself")
	}
	target := filepath.Join(drel, filepath.Base(rel))
	if _, err := root.Lstat(target); err == nil {
		return ErrExists
	}
	return root.Rename(rel, target)
}

// Delete removes a file or a whole folder. Never a data root itself.
func (f *FS) Delete(p string) error {
	root, rel, err := f.resolve(p)
	if err != nil {
		return err
	}
	defer root.Close()
	if rel == "." {
		return ErrIsRoot
	}
	return root.RemoveAll(rel)
}

func (f *FS) ReadText(p string) (string, error) {
	file, info, done, err := f.Open(p)
	if err != nil {
		return "", err
	}
	defer done()
	if info.Size() > MaxEdit {
		return "", ErrTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(file, MaxEdit+1))
	if err != nil {
		return "", err
	}
	if !utf8.Valid(b) || slices.Contains(b, 0) {
		return "", ErrNotText
	}
	return string(b), nil
}

// WriteText replaces an existing small text file atomically, keeping its permissions.
func (f *FS) WriteText(p, content string) error {
	if len(content) > MaxEdit {
		return ErrTooLarge
	}
	root, rel, err := f.resolve(p)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Stat(rel)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	tmp := filepath.Join(filepath.Dir(rel), fmt.Sprintf(".pibod-edit-%d", time.Now().UnixNano()))
	if err := root.WriteFile(tmp, []byte(content), info.Mode().Perm()); err != nil {
		return err
	}
	if err := root.Rename(tmp, rel); err != nil {
		root.Remove(tmp)
		return err
	}
	return nil
}
