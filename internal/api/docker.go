package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"pibod/internal/docker"
)

type dockerAPI struct{ d *docker.Docker }

func (a dockerAPI) containers(w http.ResponseWriter, r *http.Request) {
	cs, err := a.d.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "docker: "+err.Error())
		return
	}
	for i, c := range cs {
		if !c.HostNetwork || c.State != "running" {
			continue
		}
		// Docker knows no ports for host-network containers; the root helper reads them from /proc.
		var ports []int
		if out, err := runHelperOut(r.Context(), 5*time.Second, "container-ports", c.ID); err == nil && json.Unmarshal(out, &ports) == nil && len(ports) > 0 {
			cs[i].Ports = cs[i].Ports[:0]
			for _, p := range ports {
				cs[i].Ports = append(cs[i].Ports, strconv.Itoa(p)+"/tcp (host)")
			}
		}
	}
	writeJSON(w, cs)
}

func (a dockerAPI) stats(w http.ResponseWriter, r *http.Request) {
	st, err := a.d.AllStats(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "docker: "+err.Error())
		return
	}
	writeJSON(w, st)
}

func (a dockerAPI) action(w http.ResponseWriter, r *http.Request) {
	id, act := r.PathValue("id"), r.PathValue("action")
	if !docker.ValidRef(id) {
		writeErr(w, http.StatusBadRequest, "invalid container id")
		return
	}
	var err error
	switch act {
	case "start":
		err = a.d.Start(r.Context(), id)
	case "stop":
		err = a.d.Stop(r.Context(), id)
	case "restart":
		err = a.d.Restart(r.Context(), id)
	case "remove":
		err = a.d.Remove(r.Context(), id)
	default:
		writeErr(w, http.StatusNotFound, "unknown action")
		return
	}
	slog.Info("container action", "id", id, "action", act, "err", err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// logs streams container logs over SSE: the last `tail` lines, then new lines as they come.
func (a dockerAPI) logs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !docker.ValidRef(id) {
		writeErr(w, http.StatusBadRequest, "invalid container id")
		return
	}
	tail, err := strconv.Atoi(r.URL.Query().Get("tail"))
	if err != nil || tail < 0 || tail > 10000 {
		tail = 200
	}
	send, ok := sseStart(w)
	if !ok {
		return
	}
	// Batch lines so a log burst doesn't become thousands of tiny events.
	batch := []string{}
	last := time.Now()
	err = a.d.Logs(r.Context(), id, tail, true, func(l string) error {
		batch = append(batch, l)
		if len(batch) >= 200 || time.Since(last) > 200*time.Millisecond {
			last = time.Now()
			err := send(batch)
			batch = batch[:0]
			return err
		}
		return nil
	})
	if len(batch) > 0 {
		send(batch)
	}
	if err != nil && r.Context().Err() == nil {
		send(map[string]string{"error": err.Error()})
	}
}

func (a dockerAPI) images(w http.ResponseWriter, r *http.Request) {
	im, err := a.d.Images(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "docker: "+err.Error())
		return
	}
	writeJSON(w, im)
}

func (a dockerAPI) pull(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Ref string `json:"ref"`
	}
	if err := readJSON(r, &req); err != nil || req.Ref == "" {
		writeErr(w, http.StatusBadRequest, "image reference required")
		return
	}
	slog.Info("image pull", "ref", req.Ref)
	if err := a.d.Pull(r.Context(), req.Ref); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (a dockerAPI) prune(w http.ResponseWriter, r *http.Request) {
	var req struct {
		All bool `json:"all"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	n, err := a.d.Prune(r.Context(), req.All)
	slog.Info("image prune", "all", req.All, "reclaimed", n, "err", err)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, map[string]uint64{"reclaimed": n})
}

func (a dockerAPI) volumes(w http.ResponseWriter, r *http.Request) {
	v, err := a.d.Volumes(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "docker: "+err.Error())
		return
	}
	writeJSON(w, v)
}
