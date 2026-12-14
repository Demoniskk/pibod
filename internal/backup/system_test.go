package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func makeTar(t *testing.T, files map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestReadArchiveAllowList(t *testing.T) {
	stacks := t.TempDir()
	b := makeTar(t, map[string]string{
		"manifest.json":               `{"version":"x","created":"2026-12-14T00:00:00Z"}`,
		"system/etc/fstab":            "UUID=x /mnt/data ext4 noatime,nofail 0 2\n",
		"system/etc/shadow":           "root::0:", // not on the list
		"system/../etc/passwd":        "evil",
		"../../etc/cron.d/evil":       "evil",
		"stacks/app/compose.yaml":     "services: {}\n",
		"stacks/app/.env":             "A=1\n",
		"stacks/app/data.db":          "not a stack file",
		"stacks/../../etc/x":          "evil",
		"stacks/Bad/compose.yaml":     "bad name",
		"stacks/app/sub/compose.yaml": "nested",
	})
	m, changes, err := ReadArchive(bytes.NewReader(b), stacks)
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != "x" {
		t.Errorf("manifest: %+v", m)
	}
	var paths []string
	for _, c := range changes {
		paths = append(paths, filepath.ToSlash(c.Path))
	}
	slices.Sort(paths)
	want := []string{"/etc/fstab", filepath.ToSlash(filepath.Join(stacks, "app", ".env")), filepath.ToSlash(filepath.Join(stacks, "app", "compose.yaml"))}
	slices.Sort(want)
	if !slices.Equal(paths, want) {
		t.Fatalf("restorable paths = %q, want %q", paths, want)
	}

	if _, _, err := ReadArchive(bytes.NewReader(makeTar(t, map[string]string{"system/etc/fstab": "x"})), stacks); err == nil {
		t.Error("archive without manifest must be rejected")
	}
	if _, _, err := ReadArchive(bytes.NewReader([]byte("garbage")), stacks); err == nil {
		t.Error("garbage must be rejected")
	}
}

func TestApplyStacks(t *testing.T) {
	stacks := t.TempDir()
	os.MkdirAll(filepath.Join(stacks, "app"), 0o755)
	os.WriteFile(filepath.Join(stacks, "app", "compose.yaml"), []byte("services: {}\n"), 0o644)
	b := makeTar(t, map[string]string{
		"manifest.json":           `{"created":"2026-12-14T00:00:00Z"}`,
		"stacks/app/compose.yaml": "services: {}\n",
		"stacks/new/compose.yaml": "services:\n  x: {}\n",
	})
	_, changes, err := ReadArchive(bytes.NewReader(b), stacks)
	if err != nil {
		t.Fatal(err)
	}
	written, err := Apply(changes)
	if err != nil || len(written) != 1 {
		t.Fatalf("written=%v err=%v (unchanged file must be skipped)", written, err)
	}
	if got, _ := os.ReadFile(filepath.Join(stacks, "new", "compose.yaml")); string(got) != "services:\n  x: {}\n" {
		t.Errorf("restored content %q", got)
	}
}

func TestCreateSystemAndRotate(t *testing.T) {
	dir, stacks := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(stacks, "app"), 0o755)
	os.WriteFile(filepath.Join(stacks, "app", "compose.yaml"), []byte("services: {}\n"), 0o644)
	os.WriteFile(filepath.Join(stacks, "app", "big.db"), []byte("data"), 0o644)
	if _, err := CreateSystem(dir, stacks, "Bad Reason", "v", nil); err == nil {
		t.Error("invalid reason accepted")
	}
	out, err := CreateSystem(dir, stacks, "manual", "v1", map[string]string{"uuid": "/mnt/data"})
	if err != nil {
		t.Fatal(err)
	}
	if !ValidBackupName(filepath.Base(out)) {
		t.Errorf("name %q does not match the pattern", filepath.Base(out))
	}
	f, _ := os.Open(out)
	m, changes, err := ReadArchive(f, stacks)
	f.Close()
	if err != nil || m.Version != "v1" || m.Disks["uuid"] != "/mnt/data" {
		t.Fatalf("manifest %+v err %v", m, err)
	}
	if slices.Contains(m.Files, "stacks/app/big.db") || !slices.Contains(m.Files, "stacks/app/compose.yaml") {
		t.Errorf("files %v", m.Files)
	}
	if len(changes) == 0 || changes[0].Status != "same" {
		t.Errorf("fresh backup should match current state: %+v", changes)
	}
	for i := range 20 {
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("pibod-system-20200101-%06d-x.tar.gz", i)), nil, 0o600)
	}
	os.WriteFile(filepath.Join(dir, "unrelated.txt"), nil, 0o600)
	rotate(dir, 5)
	entries, _ := os.ReadDir(dir)
	if len(entries) != 6 { // 5 backups + unrelated file
		t.Errorf("after rotate: %d entries", len(entries))
	}
	if _, err := os.Stat(out); err != nil {
		t.Error("rotation removed the newest backup")
	}
}

func TestEncryptRoundTrip(t *testing.T) {
	plain := []byte("secret config")
	enc, err := Encrypt("correct horse", plain)
	if err != nil || !IsEncrypted(enc) || bytes.Contains(enc, plain) {
		t.Fatalf("encrypt: %v", err)
	}
	if got, err := Decrypt("correct horse", enc); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("decrypt: %q %v", got, err)
	}
	if _, err := Decrypt("wrong password", enc); err == nil {
		t.Error("wrong password accepted")
	}
	enc[len(enc)-1] ^= 1
	if _, err := Decrypt("correct horse", enc); err == nil {
		t.Error("tampered file accepted")
	}
	if _, err := Encrypt("short", plain); err == nil {
		t.Error("short password accepted")
	}
}
