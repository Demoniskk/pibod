// Package disks lists block devices, usage, I/O rates and SMART data, and implements the
// guarded root-side disk operations run by `pibod helper`.
package disks

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type Device struct {
	Name       string   `json:"name"`
	Size       uint64   `json:"size"`
	Type       string   `json:"type"`
	FSType     string   `json:"fstype"`
	Mountpoint string   `json:"mountpoint"`
	UUID       string   `json:"uuid"`
	Label      string   `json:"label"`
	Model      string   `json:"model"`
	Serial     string   `json:"serial"`
	Tran       string   `json:"tran"`
	Children   []Device `json:"children,omitempty"`
	Boot       bool     `json:"boot"`            // part of the boot device: every operation is blocked
	Usage      *Usage   `json:"usage,omitempty"` // only for mounted filesystems
}

type Usage struct {
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
	Free  uint64 `json:"free"` // available to unprivileged users
}

// ParseLsblk parses `lsblk -J -b -o NAME,SIZE,TYPE,FSTYPE,MOUNTPOINT,UUID,MODEL,SERIAL,TRAN,LABEL`,
// drops virtual devices (zram, loop, ram) and marks every disk that holds / or /boot as Boot.
func ParseLsblk(b []byte) ([]Device, error) {
	var raw struct {
		Blockdevices []Device `json:"blockdevices"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("parse lsblk: %w", err)
	}
	var out []Device
	for _, d := range raw.Blockdevices {
		if strings.HasPrefix(d.Name, "zram") || strings.HasPrefix(d.Name, "loop") || strings.HasPrefix(d.Name, "ram") {
			continue
		}
		if holdsBoot(d) {
			markBoot(&d)
		}
		out = append(out, d)
	}
	return out, nil
}

func holdsBoot(d Device) bool {
	switch d.Mountpoint {
	case "/", "/boot", "/boot/firmware":
		return true
	}
	for _, c := range d.Children {
		if holdsBoot(c) {
			return true
		}
	}
	return false
}

func markBoot(d *Device) {
	d.Boot = true
	for i := range d.Children {
		markBoot(&d.Children[i])
	}
}

func lsblk(ctx context.Context) ([]Device, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "lsblk", "-J", "-b", "-o", "NAME,SIZE,TYPE,FSTYPE,MOUNTPOINT,UUID,MODEL,SERIAL,TRAN,LABEL").Output()
	if err != nil {
		return nil, fmt.Errorf("lsblk: %w", err)
	}
	return ParseLsblk(out)
}

// List returns all real disks with usage filled in for mounted filesystems.
func List(ctx context.Context) ([]Device, error) {
	devs, err := lsblk(ctx)
	if err != nil {
		return nil, err
	}
	var fill func(d *Device)
	fill = func(d *Device) {
		if d.Mountpoint != "" && d.Mountpoint != "[SWAP]" {
			d.Usage = statfs(d.Mountpoint)
		}
		for i := range d.Children {
			fill(&d.Children[i])
		}
	}
	for i := range devs {
		fill(&devs[i])
	}
	return devs, nil
}

// Find returns the device (disk or partition) with the given name and whether it is on the boot disk.
func Find(devs []Device, name string) (Device, bool) {
	for _, d := range devs {
		if d.Name == name {
			return d, true
		}
		if c, ok := Find(d.Children, name); ok {
			return c, true
		}
	}
	return Device{}, false
}

// FindUUID returns the filesystem with the given UUID.
func FindUUID(devs []Device, uuid string) (Device, bool) {
	for _, d := range devs {
		if d.UUID != "" && d.UUID == uuid {
			return d, true
		}
		if c, ok := FindUUID(d.Children, uuid); ok {
			return c, true
		}
	}
	return Device{}, false
}
