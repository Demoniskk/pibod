// Package config loads and saves PiBod's single YAML config file.
package config

import (
	"errors"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

const DefaultPath = "/etc/pibod/config.yaml"

type Config struct {
	Listen       string   `yaml:"listen"`
	DataRoots    []string `yaml:"data_roots"`
	PasswordHash string   `yaml:"password_hash"`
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
