package disks

import (
	"os"
	"slices"
	"testing"
)

func TestParseLsblk(t *testing.T) {
	b, err := os.ReadFile("testdata/lsblk.json")
	if err != nil {
		t.Fatal(err)
	}
	devs, err := ParseLsblk(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(devs) != 2 {
		t.Fatalf("want sda + mmcblk0 (zram dropped), got %d", len(devs))
	}
	sda, _ := Find(devs, "sda")
	if sda.Boot || sda.Children[0].Boot || sda.Tran != "usb" {
		t.Errorf("sda: %+v", sda)
	}
	for _, n := range []string{"mmcblk0", "mmcblk0p1", "mmcblk0p2"} {
		if d, ok := Find(devs, n); !ok || !d.Boot {
			t.Errorf("%s must be marked boot", n)
		}
	}
	if d, ok := FindUUID(devs, "bfcda0e1-f966-4559-ba48-c40257e432b1"); !ok || d.Name != "sda1" || d.Mountpoint != "/mnt/data" {
		t.Errorf("FindUUID: %+v", d)
	}
	if _, err := ParseLsblk([]byte("not json")); err == nil {
		t.Error("want error on bad json")
	}
}

func TestParseSmart(t *testing.T) {
	b, _ := os.ReadFile("testdata/smart_ata.json")
	s, err := ParseSmart(b)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Available || s.Passed == nil || !*s.Passed || s.TempC == nil || *s.TempC != 38 || s.PowerOnHours == nil || *s.PowerOnHours < 32000 || len(s.Attributes) == 0 {
		t.Errorf("ata: %+v", s)
	}
	b, _ = os.ReadFile("testdata/smart_unavailable.json")
	if s, err := ParseSmart(b); err != nil || s.Available || s.Message == "" {
		t.Errorf("unavailable: %+v %v", s, err)
	}
	if _, err := ParseSmart(nil); err == nil {
		t.Error("want error on empty output")
	}
}

func TestParseDiskstats(t *testing.T) {
	m := ParseDiskstats("   8       0 sda 7118 8827 131592 150961 177 162 2776 492 0 19536 151723 0 0 0 0 71 269\nshort line\n")
	if m["sda"] != [2]uint64{131592, 2776} || len(m) != 1 {
		t.Fatalf("got %v", m)
	}
}

func TestValidators(t *testing.T) {
	tests := []struct {
		fn   func(string) bool
		in   string
		want bool
	}{
		{ValidUUID, "bfcda0e1-f966-4559-ba48-c40257e432b1", true},
		{ValidUUID, "1A86-151B", true},
		{ValidUUID, "../etc", false},
		{ValidUUID, "x; rm -rf /", false},
		{ValidName, "data2", true},
		{ValidName, "../etc", false},
		{ValidName, "a/b", false},
		{ValidName, "", false},
		{ValidName, "-rf", false},
		{ValidDisk, "sda", true},
		{ValidDisk, "nvme0n1", true},
		{ValidDisk, "sda1", false},
		{ValidDisk, "/dev/sda", false},
		{ValidLabel, "backup", true},
		{ValidLabel, "has space", false},
	}
	for _, tt := range tests {
		if got := tt.fn(tt.in); got != tt.want {
			t.Errorf("%q: got %v want %v", tt.in, got, tt.want)
		}
	}
}

func TestFstab(t *testing.T) {
	if got := FstabLine("abcd1234-0000", "/mnt/b", "ext4"); got != "UUID=abcd1234-0000 /mnt/b ext4 noatime,nofail 0 2" {
		t.Errorf("ext4 line: %q", got)
	}
	if got := FstabLine("1A86-151B", "/mnt/usb", "exfat"); got != "UUID=1A86-151B /mnt/usb exfat noatime,uid=pibod-share,gid=pibod-share,umask=002,nofail 0 0" {
		t.Errorf("exfat line: %q", got)
	}
	lines := []string{"# comment", "UUID=AAA / ext4 rw 0 1", "uuid=bbb /mnt/x ext4 noatime,nofail 0 2", "UUID=bbbc /mnt/y ext4 rw 0 2"}
	got := withoutUUID(lines, "bbb")
	if !slices.Equal(got, []string{"# comment", "UUID=AAA / ext4 rw 0 1", "UUID=bbbc /mnt/y ext4 rw 0 2"}) {
		t.Errorf("withoutUUID: %q", got)
	}
	if len(lines) != 4 {
		t.Error("withoutUUID must not modify its input")
	}
}

func TestHelperRejectsBadArgs(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"disk-mount", "../x", "data"},
		{"disk-mount", "bfcda0e1-f966-4559-ba48-c40257e432b1", "../../etc"},
		{"disk-format", "sda1", "x"},
		{"disk-format", "sda", "bad label"},
		{"disk-unmount", "abcd-1234", "--force"},
		{"rm", "-rf", "/"},
	} {
		if err := RunHelper(args); err == nil {
			t.Errorf("%q: want error", args)
		}
	}
}
