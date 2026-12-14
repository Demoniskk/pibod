package smb

import (
	"bufio"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

type Session struct {
	PID        int      `json:"pid"`
	User       string   `json:"user"`
	Machine    string   `json:"machine"`
	Protocol   string   `json:"protocol"`
	Encryption string   `json:"encryption"`
	Shares     []string `json:"shares"`
}

type OpenFile struct {
	PID   int    `json:"pid"`
	Share string `json:"share"` // share path
	Name  string `json:"name"`
}

type Status struct {
	Sessions []Session  `json:"sessions"`
	Files    []OpenFile `json:"files"`
}

// ParseStatusJSON parses `smbstatus -j` (Samba 4.16+).
func ParseStatusJSON(b []byte) (Status, error) {
	type sid struct {
		PID string `json:"pid"`
	}
	var raw struct {
		Sessions map[string]struct {
			ServerID      sid    `json:"server_id"`
			Username      string `json:"username"`
			RemoteMachine string `json:"remote_machine"`
			Dialect       string `json:"session_dialect"`
			Encryption    struct {
				Cipher string `json:"cipher"`
			} `json:"encryption"`
		} `json:"sessions"`
		Tcons map[string]struct {
			ServerID sid    `json:"server_id"`
			Service  string `json:"service"`
		} `json:"tcons"`
		OpenFiles map[string]struct {
			ServicePath string `json:"service_path"`
			Filename    string `json:"filename"`
			Opens       map[string]struct {
				ServerID sid `json:"server_id"`
			} `json:"opens"`
		} `json:"open_files"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return Status{}, err
	}
	st := Status{Sessions: []Session{}, Files: []OpenFile{}}
	shares := map[int][]string{}
	for _, t := range raw.Tcons {
		if t.Service == "IPC$" { // internal pipe share every client opens
			continue
		}
		pid, _ := strconv.Atoi(t.ServerID.PID)
		shares[pid] = append(shares[pid], t.Service)
	}
	for _, s := range raw.Sessions {
		pid, _ := strconv.Atoi(s.ServerID.PID)
		sh := shares[pid]
		slices.Sort(sh)
		st.Sessions = append(st.Sessions, Session{PID: pid, User: s.Username, Machine: s.RemoteMachine, Protocol: s.Dialect, Encryption: s.Encryption.Cipher, Shares: slices.Compact(sh)})
	}
	for _, f := range raw.OpenFiles {
		for _, o := range f.Opens {
			pid, _ := strconv.Atoi(o.ServerID.PID)
			st.Files = append(st.Files, OpenFile{PID: pid, Share: f.ServicePath, Name: f.Filename})
		}
	}
	slices.SortFunc(st.Sessions, func(a, b Session) int { return a.PID - b.PID })
	slices.SortFunc(st.Files, func(a, b OpenFile) int { return strings.Compare(a.Share+"/"+a.Name, b.Share+"/"+b.Name) })
	return st, nil
}

// ParseStatusText is the fallback for `smbstatus -b` (sessions only) on Samba without -j.
func ParseStatusText(s string) Status {
	st := Status{Sessions: []Session{}, Files: []OpenFile{}}
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 5 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			continue // header and separator lines
		}
		// PID Username Group Machine (ip) Protocol-Version Encryption Signing
		sess := Session{PID: pid, User: f[1], Machine: f[3]}
		for _, x := range f[4:] {
			if strings.HasPrefix(x, "SMB") || strings.HasPrefix(x, "NT1") {
				sess.Protocol = x
				break
			}
		}
		st.Sessions = append(st.Sessions, sess)
	}
	return st
}
