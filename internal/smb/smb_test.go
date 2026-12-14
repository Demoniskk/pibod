package smb

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pibod/internal/config"
)

var update = flag.Bool("update", false, "rewrite golden files")

var roots = []string{"/mnt/data"}

func base() config.SMB {
	return config.SMB{Enabled: true, ServerName: "pibod", Workgroup: "WORKGROUP", Guest: true,
		Users: []config.SMBUser{{Name: "alice", Enabled: true}, {Name: "bob", Enabled: true}, {Name: "carol", Enabled: true}}}
}

func TestGolden(t *testing.T) {
	tests := map[string]config.SMB{}

	s := base()
	s.Shares = []config.Share{{Name: "Media", Path: "/mnt/data/Media", Comment: "Movies and shows", Browseable: true, Access: "guest"}}
	tests["guest_readonly"] = s

	s = base()
	s.Shares = []config.Share{{Name: "Dropbox", Path: "/mnt/data/dropbox/", Browseable: true, Access: "guest", GuestOnly: true, GuestWrite: true, Recycle: true}}
	tests["guest_writable"] = s

	s = base()
	s.Guest, s.MacOS = false, true
	s.Shares = []config.Share{{Name: "Family", Path: "/mnt/data/family", Access: "password", Recycle: true,
		Users: map[string]string{"carol": "r", "alice": "rw", "bob": "r"}}}
	tests["password_mixed"] = s

	for name, s := range tests {
		t.Run(name, func(t *testing.T) {
			if err := Validate(&s, roots); err != nil {
				t.Fatal(err)
			}
			got := GenerateGlobal(s) + "\n#### shares\n" + GenerateShares(s)
			golden := filepath.Join("testdata", name+".conf")
			if *update {
				os.WriteFile(golden, []byte(got), 0o644)
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("mismatch with %s:\n%s", golden, got)
			}
		})
	}
}

func TestValidateRejects(t *testing.T) {
	share := func(f func(*config.Share)) config.SMB {
		s := base()
		sh := config.Share{Name: "Media", Path: "/mnt/data/Media", Access: "guest"}
		f(&sh)
		s.Shares = []config.Share{sh}
		return s
	}
	cases := map[string]config.SMB{
		"path outside":       share(func(s *config.Share) { s.Path = "/etc" }),
		"path traversal":     share(func(s *config.Share) { s.Path = "/mnt/data/../etc" }),
		"sd card root":       share(func(s *config.Share) { s.Path = "/" }),
		"prefix trick":       share(func(s *config.Share) { s.Path = "/mnt/data2" }),
		"newline in comment": share(func(s *config.Share) { s.Comment = "x\n   root preexec = /bin/sh" }),
		"newline in path":    share(func(s *config.Share) { s.Path = "/mnt/data/x\n   root preexec = /bin/sh" }),
		"bracket name":       share(func(s *config.Share) { s.Name = "x]\n[global" }),
		"reserved name":      share(func(s *config.Share) { s.Name = "global" }),
		"bad access":         share(func(s *config.Share) { s.Access = "public" }),
		"unknown user":       share(func(s *config.Share) { s.Access = "password"; s.Users = map[string]string{"mallory": "rw"} }),
		"bad perm":           share(func(s *config.Share) { s.Access = "password"; s.Users = map[string]string{"alice": "admin"} }),
		"no users":           share(func(s *config.Share) { s.Access = "password" }),
	}
	s := share(func(*config.Share) {})
	s.Guest = false
	cases["guest share without guest support"] = s
	s = base()
	s.ServerName = "has space"
	cases["server name"] = s
	s = base()
	s.Users = append(s.Users, config.SMBUser{Name: "root"})
	cases["reserved user"] = s
	s = base()
	s.Shares = []config.Share{{Name: "A", Path: "/mnt/data/a", Access: "guest"}, {Name: "a", Path: "/mnt/data/b", Access: "guest"}}
	cases["duplicate share"] = s

	for name, s := range cases {
		if err := Validate(&s, roots); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestNoSMB1(t *testing.T) {
	for _, g := range []bool{true, false} {
		s := base()
		s.Guest = g
		if out := GenerateGlobal(s); !strings.Contains(out, "server min protocol = SMB2") || strings.Contains(out, "NT1") {
			t.Errorf("SMB1 must never be allowed:\n%s", out)
		}
	}
}

func TestParseStatus(t *testing.T) {
	b, _ := os.ReadFile("testdata/status.json")
	st, err := ParseStatusJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Sessions) != 2 || st.Sessions[0].PID != 4242 || st.Sessions[0].User != "alice" || st.Sessions[0].Protocol != "SMB3_11" ||
		st.Sessions[0].Encryption != "AES-128-GCM" || strings.Join(st.Sessions[0].Shares, ",") != "Family,Media" || st.Sessions[1].Shares[0] != "Media" {
		t.Errorf("sessions: %+v", st.Sessions)
	}
	if len(st.Files) != 1 || st.Files[0].Name != "Movies/a.mkv" || st.Files[0].PID != 4242 {
		t.Errorf("files: %+v", st.Files)
	}
	empty, err := ParseStatusJSON([]byte(`{"timestamp":"x","sessions":{},"tcons":{},"open_files":{}}`))
	if err != nil || len(empty.Sessions) != 0 || empty.Files == nil {
		t.Errorf("empty: %+v %v", empty, err)
	}
	if _, err := ParseStatusJSON([]byte("smbstatus only works as root!")); err == nil {
		t.Error("want error on non-JSON")
	}

	text := `
Samba version 4.13.13
PID     Username     Group        Machine                                   Protocol Version  Encryption           Signing
----------------------------------------------------------------------------------------------------------------------------------------
4242    alice        pibod-share  192.168.0.20 (ipv4:192.168.0.20:51234)    SMB3_11           -                    partial(AES-128-CMAC)
`
	ts := ParseStatusText(text)
	if len(ts.Sessions) != 1 || ts.Sessions[0].PID != 4242 || ts.Sessions[0].User != "alice" || ts.Sessions[0].Machine != "192.168.0.20" || ts.Sessions[0].Protocol != "SMB3_11" {
		t.Errorf("text: %+v", ts.Sessions)
	}
}
