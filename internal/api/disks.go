package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"pibod/internal/disks"
)

const helperPath = "/usr/local/lib/pibod/pibod-helper"

// runHelperOut calls the root helper through sudo (allow-listed in deploy/sudoers) and returns
// its stdout; on failure the error carries the helper's stderr.
func runHelperOut(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	return runHelperIO(ctx, timeout, nil, args...)
}

// runHelperIO is runHelperOut with stdin (JSON settings, passwords: never on the command line).
func runHelperIO(ctx context.Context, timeout time.Duration, stdin io.Reader, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var stderr strings.Builder
	cmd := exec.CommandContext(ctx, "sudo", append([]string{"-n", helperPath}, args...)...)
	cmd.Stdin = stdin
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimPrefix(strings.TrimSpace(stderr.String()), "pibod: ")
		if msg == "" {
			msg = err.Error()
		}
		return out, fmt.Errorf("%s", msg)
	}
	return out, nil
}

func runHelper(ctx context.Context, timeout time.Duration, args ...string) error {
	_, err := runHelperOut(ctx, timeout, args...)
	return err
}

func handleDisks(w http.ResponseWriter, r *http.Request) {
	devs, err := disks.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, devs)
}

func handleDiskSmart(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !disks.ValidDisk(name) {
		writeErr(w, http.StatusBadRequest, "invalid disk name")
		return
	}
	writeJSON(w, disks.ReadSmart(r.Context(), name))
}

// handleDiskIO streams read/write rates for every whole disk every 2 s.
func handleDiskIO(w http.ResponseWriter, r *http.Request) {
	devs, err := disks.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	names := make([]string, 0, len(devs))
	for _, d := range devs {
		names = append(names, d.Name)
	}
	send, ok := sseStart(w)
	if !ok {
		return
	}
	var s disks.IOSampler
	s.Sample(names)
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
			if err := send(s.Sample(names)); err != nil {
				return
			}
		}
	}
}

// findFS looks up a filesystem by UUID and refuses the boot disk (the helper checks again as root).
func findFS(w http.ResponseWriter, r *http.Request, uuid string) bool {
	if !disks.ValidUUID(uuid) {
		writeErr(w, http.StatusBadRequest, "invalid uuid")
		return false
	}
	devs, err := disks.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return false
	}
	d, ok := disks.FindUUID(devs, uuid)
	if !ok {
		writeErr(w, http.StatusNotFound, "filesystem not found")
		return false
	}
	if d.Boot {
		writeErr(w, http.StatusForbidden, "the boot device can't be changed from PiBod")
		return false
	}
	return true
}

func handleDiskMount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UUID    string `json:"uuid"`
		Name    string `json:"name"`
		Persist bool   `json:"persist"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !disks.ValidName(req.Name) {
		writeErr(w, http.StatusBadRequest, "mount name: letters, digits, - and _ only (max 32)")
		return
	}
	if !findFS(w, r, req.UUID) {
		return
	}
	if req.Persist && !backupBeforeChange(w, r, "fstab") {
		return
	}
	args := []string{"disk-mount", req.UUID, req.Name}
	if req.Persist {
		args = append(args, "--persist")
	}
	slog.Info("disk mount", "uuid", req.UUID, "name", req.Name, "persist", req.Persist)
	if err := runHelper(r.Context(), time.Minute, args...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func handleDiskUnmount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UUID   string `json:"uuid"`
		Forget bool   `json:"forget"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !findFS(w, r, req.UUID) {
		return
	}
	if req.Forget && !backupBeforeChange(w, r, "fstab") {
		return
	}
	args := []string{"disk-unmount", req.UUID}
	if req.Forget {
		args = append(args, "--forget")
	}
	slog.Info("disk unmount", "uuid", req.UUID, "forget", req.Forget)
	if err := runHelper(r.Context(), time.Minute, args...); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// handleDiskFormat needs the exact device name typed in Confirm plus a second explicit confirmation.
func handleDiskFormat(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Disk         string `json:"disk"`
		Label        string `json:"label"`
		Confirm      string `json:"confirm"`
		ConfirmAgain bool   `json:"confirm_again"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !disks.ValidDisk(req.Disk) || !disks.ValidLabel(req.Label) {
		writeErr(w, http.StatusBadRequest, "invalid disk or label (label: letters, digits, - and _, max 16)")
		return
	}
	if req.Confirm != req.Disk || !req.ConfirmAgain {
		writeErr(w, http.StatusBadRequest, "type the exact device name and confirm twice")
		return
	}
	devs, err := disks.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	d, ok := disks.Find(devs, req.Disk)
	if !ok || d.Type != "disk" {
		writeErr(w, http.StatusNotFound, "disk not found")
		return
	}
	if d.Boot {
		writeErr(w, http.StatusForbidden, "the boot device can't be changed from PiBod")
		return
	}
	if !backupBeforeChange(w, r, "format") {
		return
	}
	slog.Warn("disk format requested", "disk", req.Disk, "model", d.Model, "serial", d.Serial, "label", req.Label, "ip", clientIP(r))
	if err := runHelper(r.Context(), 15*time.Minute, "disk-format", req.Disk, req.Label); err != nil {
		slog.Error("disk format failed", "disk", req.Disk, "err", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Warn("disk formatted", "disk", req.Disk, "label", req.Label)
	writeJSON(w, map[string]bool{"ok": true})
}
