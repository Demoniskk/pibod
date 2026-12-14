package files

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setup makes base/{data,data2,secret}; only data is a root.
func setup(t *testing.T) (*FS, string, string) {
	base := t.TempDir()
	data := filepath.Join(base, "data")
	for _, d := range []string{"data/Media/Movies", "data2", "secret"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(base, "secret", "passwd"), []byte("root:x"), 0o644)
	os.WriteFile(filepath.Join(base, "data2", "x"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(data, "Media", "note.txt"), []byte("hello"), 0o644)
	return &FS{Roots: []string{filepath.ToSlash(data)}}, filepath.ToSlash(data), filepath.ToSlash(base)
}

func TestTraversalRejected(t *testing.T) {
	f, data, base := setup(t)
	for _, p := range []string{
		data + "/../secret",
		data + "/Media/../../secret/passwd",
		base + "/secret/passwd",
		base + "/data2/x", // sibling sharing the root's prefix
		data + "2/x",
		"../secret",
		"secret/passwd",
		"/etc/passwd",
		"",
	} {
		if _, err := f.List(p); !errors.Is(err, ErrOutside) {
			t.Errorf("List(%q): want ErrOutside, got %v", p, err)
		}
		if _, err := f.ReadText(p); !errors.Is(err, ErrOutside) {
			t.Errorf("ReadText(%q): want ErrOutside, got %v", p, err)
		}
		if err := f.Delete(p); !errors.Is(err, ErrOutside) {
			t.Errorf("Delete(%q): want ErrOutside, got %v", p, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(base, "secret", "passwd")); string(b) != "root:x" {
		t.Fatal("file outside the root was touched")
	}
}

func TestSymlinkEscape(t *testing.T) {
	f, data, base := setup(t)
	if err := os.Symlink(filepath.Join(base, "secret"), filepath.Join(data, "escape")); err != nil {
		t.Skip("symlinks not available:", err)
	}
	os.Symlink("Media", filepath.Join(data, "inside"))                         // relative: followed
	os.Symlink(filepath.Join(data, "Media"), filepath.Join(data, "absinside")) // absolute: os.Root refuses

	if _, err := f.List(data + "/escape"); err == nil {
		t.Error("listing through an escaping symlink must fail")
	}
	if _, err := f.ReadText(data + "/escape/passwd"); err == nil {
		t.Error("reading through an escaping symlink must fail")
	}
	if _, err := f.Upload(data+"/escape", "evil", strings.NewReader("x"), true); err == nil {
		t.Error("uploading through an escaping symlink must fail")
	}
	if _, err := os.Stat(filepath.Join(base, "secret", "evil")); err == nil {
		t.Error("file was written outside the root")
	}
	entries, _ := f.List(data)
	for _, e := range entries {
		if e.Name == "escape" && !e.Broken {
			t.Error("escaping symlink should be listed as broken")
		}
		if e.Name == "absinside" && !e.Broken {
			t.Error("absolute symlink should be listed as broken")
		}
		if e.Name == "inside" && (e.Broken || !e.Dir) {
			t.Error("symlink inside the root should work")
		}
	}
	if _, err := f.List(data + "/inside/Movies"); err != nil {
		t.Errorf("symlink inside root: %v", err)
	}
	// Deleting the link removes the link only, never the target.
	if err := f.Delete(data + "/escape"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "secret", "passwd")); err != nil {
		t.Fatal("deleting a symlink removed its target")
	}
}

func TestOperations(t *testing.T) {
	f, data, _ := setup(t)
	if err := f.Delete(data); !errors.Is(err, ErrIsRoot) {
		t.Errorf("delete root: %v", err)
	}
	if err := f.Delete(data + "/Media/.."); !errors.Is(err, ErrIsRoot) {
		t.Errorf("delete root via ..: %v", err)
	}
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "x\x00"} {
		if err := f.Mkdir(data, bad); !errors.Is(err, ErrBadName) {
			t.Errorf("Mkdir(%q): %v", bad, err)
		}
	}
	if err := f.Mkdir(data, "new"); err != nil {
		t.Fatal(err)
	}
	if n, err := f.Upload(data+"/new", "a.txt", strings.NewReader("abc"), false); err != nil || n != 3 {
		t.Fatalf("upload: %d %v", n, err)
	}
	if _, err := f.Upload(data+"/new", "a.txt", strings.NewReader("zzz"), false); !errors.Is(err, ErrExists) {
		t.Errorf("upload without overwrite: %v", err)
	}
	if txt, _ := f.ReadText(data + "/new/a.txt"); txt != "abc" {
		t.Errorf("content after refused overwrite: %q", txt)
	}
	if err := f.WriteText(data+"/new/a.txt", "edited"); err != nil {
		t.Fatal(err)
	}
	if err := f.Rename(data+"/new/a.txt", "b.txt"); err != nil {
		t.Fatal(err)
	}
	if err := f.Rename(data+"/new/b.txt", "../b.txt"); !errors.Is(err, ErrBadName) {
		t.Errorf("rename with slash: %v", err)
	}
	if err := f.Move(data+"/new/b.txt", data+"/Media"); err != nil {
		t.Fatal(err)
	}
	if err := f.Move(data+"/Media", data+"/Media/Movies"); err == nil {
		t.Error("moving a folder into itself must fail")
	}
	if txt, _ := f.ReadText(data + "/Media/b.txt"); txt != "edited" {
		t.Errorf("after move: %q", txt)
	}
	entries, err := f.List(data + "/new")
	if err != nil || len(entries) != 0 {
		t.Errorf("leftover temp files: %+v %v", entries, err)
	}
	if err := f.Delete(data + "/new"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(data, "bin"), []byte{0xff, 0x00, 0x01}, 0o644)
	if _, err := f.ReadText(data + "/bin"); !errors.Is(err, ErrNotText) {
		t.Errorf("binary as text: %v", err)
	}
}
