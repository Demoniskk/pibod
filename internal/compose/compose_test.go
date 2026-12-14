package compose

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestValidName(t *testing.T) {
	for in, want := range map[string]bool{"jellyfin": true, "my-app_2": true, "Jelly": false, "../x": false, "": false, "-x": false, "a b": false} {
		if ValidName(in) != want {
			t.Errorf("%q: want %v", in, want)
		}
	}
}

func TestListGetRenameDelete(t *testing.T) {
	s := &Stacks{Dir: t.TempDir()}
	write := func(p, c string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(s.path("app", composeFile), "services: {}\n")
	write(s.path("app", envFile), "A=1\n")
	write(s.path("app", "data", "db.sqlite"), "precious")
	write(s.path("empty", composeFile), "services: {}\n")
	os.MkdirAll(s.path("notastack"), 0o755)

	names, err := s.List()
	if err != nil || !slices.Equal(names, []string{"app", "empty"}) {
		t.Fatalf("List = %v %v", names, err)
	}
	st, err := s.Get("app")
	if err != nil || st.Env != "A=1\n" {
		t.Fatalf("Get = %+v %v", st, err)
	}
	if _, err := s.Get("../app"); err != ErrNotFound {
		t.Fatalf("traversal: %v", err)
	}
	if err := s.Rename("app", "empty"); err == nil {
		t.Fatal("rename onto existing stack must fail")
	}
	if err := s.Rename("app", "app2"); err != nil {
		t.Fatal(err)
	}
	removed, err := s.Delete("app2")
	if err != nil || removed {
		t.Fatalf("delete with data: removed=%v err=%v", removed, err)
	}
	if b, _ := os.ReadFile(s.path("app2", "data", "db.sqlite")); string(b) != "precious" {
		t.Fatal("delete must keep app data")
	}
	if removed, err := s.Delete("empty"); err != nil || !removed {
		t.Fatalf("delete empty: removed=%v err=%v", removed, err)
	}
}
