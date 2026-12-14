// Package config loads and saves PiBod's single YAML config file.
package config

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const DefaultPath = "/etc/pibod/config.yaml"

type Config struct {
	Listen       string      `yaml:"listen"`
	DataRoots    []string    `yaml:"data_roots"`
	PasswordHash string      `yaml:"password_hash"`
	BackupJobs   []BackupJob `yaml:"backup_jobs,omitempty"`
	SMB          SMB         `yaml:"smb"`
}

// SMB is the source of truth for the generated Samba files.
type SMB struct {
	Enabled    bool      `yaml:"enabled" json:"enabled"`
	ServerName string    `yaml:"server_name" json:"server_name"`
	Workgroup  string    `yaml:"workgroup" json:"workgroup"`
	Guest      bool      `yaml:"guest" json:"guest"` // guest support (map to guest = Bad User)
	MacOS      bool      `yaml:"macos" json:"macos"` // vfs fruit + streams_xattr
	Shares     []Share   `yaml:"shares" json:"shares"`
	Users      []SMBUser `yaml:"users" json:"users"` // users PiBod created; passwords live in Samba only
}

type Share struct {
	Name       string            `yaml:"name" json:"name"`
	Path       string            `yaml:"path" json:"path"`
	Comment    string            `yaml:"comment,omitempty" json:"comment"`
	Browseable bool              `yaml:"browseable" json:"browseable"`
	Access     string            `yaml:"access" json:"access"` // guest or password
	GuestOnly  bool              `yaml:"guest_only,omitempty" json:"guest_only"`
	GuestWrite bool              `yaml:"guest_write,omitempty" json:"guest_write"`
	Users      map[string]string `yaml:"users,omitempty" json:"users"` // user -> "r" or "rw"
	Recycle    bool              `yaml:"recycle,omitempty" json:"recycle"`
}

type SMBUser struct {
	Name    string `yaml:"name" json:"name"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
}

// BackupJob is one restic job. Password and Env are secrets: config.yaml is 0660 root:pibod.
type BackupJob struct {
	ID             string            `yaml:"id" json:"id"`
	Name           string            `yaml:"name" json:"name"`
	Sources        []string          `yaml:"sources" json:"sources"` // paths inside the data roots
	Volumes        []string          `yaml:"volumes" json:"volumes"` // docker volume names
	Repo           string            `yaml:"repo" json:"repo"`       // local path or restic URL (sftp:, s3:, b2:, rest:)
	Password       string            `yaml:"password" json:"password"`
	Env            map[string]string `yaml:"env,omitempty" json:"env"` // backend credentials
	Schedule       Schedule          `yaml:"schedule" json:"schedule"`
	Keep           Retention         `yaml:"keep" json:"keep"`
	Hooks          []Hook            `yaml:"hooks,omitempty" json:"hooks"`
	StopContainers []string          `yaml:"stop_containers,omitempty" json:"stop_containers"` // opt-in downtime
	Created        time.Time         `yaml:"created" json:"created"`
}

type Schedule struct {
	Kind       string `yaml:"kind" json:"kind"`                                   // manual, daily, weekly, hourly
	Time       string `yaml:"time,omitempty" json:"time"`                         // "03:00" for daily/weekly
	Weekday    int    `yaml:"weekday,omitempty" json:"weekday"`                   // 0 = Sunday, for weekly
	EveryHours int    `yaml:"every_hours,omitempty" json:"every_hours,omitempty"` // for hourly ("custom")
}

type Retention struct {
	Daily   int `yaml:"daily" json:"daily"`
	Weekly  int `yaml:"weekly" json:"weekly"`
	Monthly int `yaml:"monthly" json:"monthly"`
}

// Hook dumps a database inside a running container before the backup, so nothing is stopped.
type Hook struct {
	Type      string `yaml:"type" json:"type"` // postgres, mysql, sqlite
	Container string `yaml:"container" json:"container"`
	User      string `yaml:"user,omitempty" json:"user"` // postgres user (default postgres)
	Path      string `yaml:"path,omitempty" json:"path"` // sqlite file inside the container
}

// DataRoot is the main data disk path (first data root): stacks, backups and PiBod's own
// data live under it.
func (c *Config) DataRoot() string {
	if len(c.DataRoots) == 0 {
		return "/mnt/data"
	}
	return c.DataRoots[0]
}

func Load(path string) (*Config, error) {
	c := &Config{Listen: ":8080"}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(b, c); err != nil {
		return nil, err
	}
	return c, nil
}

var mu sync.Mutex

// Update re-reads the file, applies fn and saves, so concurrent writers (the server and
// `pibod passwd`) never overwrite each other's fields with stale copies.
func Update(path string, fn func(*Config) error) (*Config, error) {
	mu.Lock()
	defer mu.Unlock()
	c, err := Load(path)
	if err != nil {
		return nil, err
	}
	if err := fn(c); err != nil {
		return nil, err
	}
	return c, c.Save(path)
}

// Save writes atomically (temp file + rename) with 0660. install.sh makes /etc/pibod
// setgid root:pibod, so the new file keeps group pibod and the service can read it.
func (c *Config) Save(path string) error {
	b, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o660); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
