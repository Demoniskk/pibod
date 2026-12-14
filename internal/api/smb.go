package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"pibod/internal/config"
	"pibod/internal/smb"
)

type smbAPI struct{ cfgPath string }

func (a smbAPI) settings() (config.SMB, []string, error) {
	c, err := config.Load(a.cfgPath)
	if err != nil {
		return config.SMB{}, nil, err
	}
	s := c.SMB
	if s.ServerName == "" { // first use: install.sh left smbd running with no shares
		s.Enabled, s.ServerName, s.Workgroup = true, "pibod", "WORKGROUP"
	}
	if s.Shares == nil {
		s.Shares = []config.Share{}
	}
	if s.Users == nil {
		s.Users = []config.SMBUser{}
	}
	return s, c.DataRoots, nil
}

// change applies a mutation: validate → system backup → helper writes, testparm, reload → save config.
// If any step fails, the config file and Samba stay as they were.
func (a smbAPI) change(w http.ResponseWriter, r *http.Request, what string, mutate func(*config.SMB) error) {
	s, roots, err := a.settings()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := mutate(&s); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := smb.Validate(&s, roots); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !backupBeforeChange(w, r, "smb") {
		return
	}
	b, _ := json.Marshal(s)
	if _, err := runHelperIO(r.Context(), time.Minute, bytes.NewReader(b), "smb-apply"); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := config.Update(a.cfgPath, func(c *config.Config) error { c.SMB = s; return nil }); err != nil {
		writeErr(w, http.StatusInternalServerError, "Samba was updated but saving PiBod's config failed: "+err.Error())
		return
	}
	slog.Info("smb changed", "what", what)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a smbAPI) get(w http.ResponseWriter, r *http.Request) {
	s, roots, err := a.settings()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"settings": s, "data_roots": roots})
}

func (a smbAPI) status(w http.ResponseWriter, r *http.Request) {
	out, err := runHelperOut(r.Context(), 30*time.Second, "smb-status")
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}

func (a smbAPI) kill(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PID int `json:"pid"`
	}
	if err := readJSON(r, &req); err != nil || req.PID <= 1 {
		writeErr(w, http.StatusBadRequest, "invalid pid")
		return
	}
	if err := runHelper(r.Context(), 10*time.Second, "smb-kill", strconv.Itoa(req.PID)); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("smb session disconnected", "pid", req.PID)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a smbAPI) putSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled    bool   `json:"enabled"`
		ServerName string `json:"server_name"`
		Workgroup  string `json:"workgroup"`
		Guest      bool   `json:"guest"`
		MacOS      bool   `json:"macos"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	a.change(w, r, "settings", func(s *config.SMB) error {
		s.Enabled, s.ServerName, s.Workgroup, s.Guest, s.MacOS = req.Enabled, strings.TrimSpace(req.ServerName), strings.TrimSpace(req.Workgroup), req.Guest, req.MacOS
		return nil
	})
}

func (a smbAPI) saveShare(w http.ResponseWriter, r *http.Request) {
	var sh config.Share
	if err := readJSON(r, &sh); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	old := r.PathValue("name") // empty when creating
	a.change(w, r, "share "+sh.Name, func(s *config.SMB) error {
		i := slices.IndexFunc(s.Shares, func(x config.Share) bool { return x.Name == old })
		switch {
		case old == "":
			s.Shares = append(s.Shares, sh)
		case i < 0:
			return errors.New("share not found")
		default:
			s.Shares[i] = sh
		}
		return nil
	})
}

func (a smbAPI) deleteShare(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	a.change(w, r, "delete share "+name, func(s *config.SMB) error {
		n := len(s.Shares)
		s.Shares = slices.DeleteFunc(s.Shares, func(x config.Share) bool { return x.Name == name })
		if len(s.Shares) == n {
			return errors.New("share not found")
		}
		return nil
	})
}

func (a smbAPI) addUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !smb.ValidUser(req.Name) {
		writeErr(w, http.StatusBadRequest, "user name: lowercase letters, digits, _ and -, starting with a letter (system names are not allowed)")
		return
	}
	if len(req.Password) < 8 {
		writeErr(w, http.StatusBadRequest, "password must be at least 8 characters")
		return
	}
	s, _, err := a.settings()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if slices.ContainsFunc(s.Users, func(u config.SMBUser) bool { return u.Name == req.Name }) {
		writeErr(w, http.StatusConflict, "user already exists")
		return
	}
	if !backupBeforeChange(w, r, "smb-user") {
		return
	}
	if err := runHelper(r.Context(), time.Minute, "smb-useradd", req.Name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := runHelperIO(r.Context(), time.Minute, strings.NewReader(req.Password+"\n"), "smb-passwd", req.Name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_, err = config.Update(a.cfgPath, func(c *config.Config) error {
		if c.SMB.ServerName == "" {
			c.SMB.Enabled, c.SMB.ServerName, c.SMB.Workgroup = s.Enabled, s.ServerName, s.Workgroup
		}
		c.SMB.Users = append(c.SMB.Users, config.SMBUser{Name: req.Name, Enabled: true})
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("smb user added", "user", req.Name)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a smbAPI) setPassword(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("user")
	var req struct {
		Password string `json:"password"`
	}
	if err := readJSON(r, &req); err != nil || len(req.Password) < 8 {
		writeErr(w, http.StatusBadRequest, "password must be at least 8 characters")
		return
	}
	if !a.known(w, name) {
		return
	}
	if _, err := runHelperIO(r.Context(), time.Minute, strings.NewReader(req.Password+"\n"), "smb-passwd", name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("smb password set", "user", name)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a smbAPI) setEnabled(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("user")
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !a.known(w, name) {
		return
	}
	on := map[bool]string{true: "on", false: "off"}[req.Enabled]
	if err := runHelper(r.Context(), time.Minute, "smb-enable", name, on); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	config.Update(a.cfgPath, func(c *config.Config) error {
		for i := range c.SMB.Users {
			if c.SMB.Users[i].Name == name {
				c.SMB.Users[i].Enabled = req.Enabled
			}
		}
		return nil
	})
	writeJSON(w, map[string]bool{"ok": true})
}

func (a smbAPI) deleteUser(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("user")
	s, _, err := a.settings()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !a.known(w, name) {
		return
	}
	for _, sh := range s.Shares {
		if _, ok := sh.Users[name]; ok {
			writeErr(w, http.StatusConflict, fmt.Sprintf("remove %s from share %q first", name, sh.Name))
			return
		}
	}
	if !backupBeforeChange(w, r, "smb-user") {
		return
	}
	if err := runHelper(r.Context(), time.Minute, "smb-userdel", name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	config.Update(a.cfgPath, func(c *config.Config) error {
		c.SMB.Users = slices.DeleteFunc(c.SMB.Users, func(u config.SMBUser) bool { return u.Name == name })
		return nil
	})
	slog.Info("smb user deleted", "user", name)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a smbAPI) known(w http.ResponseWriter, name string) bool {
	s, _, err := a.settings()
	if err == nil && slices.ContainsFunc(s.Users, func(u config.SMBUser) bool { return u.Name == name }) {
		return true
	}
	writeErr(w, http.StatusNotFound, "unknown SMB user")
	return false
}

// fixPerms hands a folder tree to pibod-share so SMB users and the file browser can write.
// Recursive ownership change of user files: only on explicit confirmation.
func (a smbAPI) fixPerms(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path    string `json:"path"`
		Confirm bool   `json:"confirm"`
	}
	if err := readJSON(r, &req); err != nil || !req.Confirm {
		writeErr(w, http.StatusBadRequest, "confirmation required")
		return
	}
	slog.Warn("smb fix permissions", "path", req.Path)
	if err := runHelper(r.Context(), 20*time.Minute, "smb-fixperms", req.Path); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (a smbAPI) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/smb", a.get)
	mux.HandleFunc("GET /api/smb/status", a.status)
	mux.HandleFunc("POST /api/smb/kill", a.kill)
	mux.HandleFunc("PUT /api/smb/settings", a.putSettings)
	mux.HandleFunc("POST /api/smb/shares", a.saveShare)
	mux.HandleFunc("PUT /api/smb/shares/{name}", a.saveShare)
	mux.HandleFunc("DELETE /api/smb/shares/{name}", a.deleteShare)
	mux.HandleFunc("POST /api/smb/users", a.addUser)
	mux.HandleFunc("POST /api/smb/users/{user}/password", a.setPassword)
	mux.HandleFunc("POST /api/smb/users/{user}/enabled", a.setEnabled)
	mux.HandleFunc("DELETE /api/smb/users/{user}", a.deleteUser)
	mux.HandleFunc("POST /api/smb/fixperms", a.fixPerms)
}
