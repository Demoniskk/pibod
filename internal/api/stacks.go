package api

import (
	"errors"
	"log/slog"
	"net/http"

	"pibod/internal/compose"
	"pibod/internal/docker"
)

type stacksAPI struct {
	s *compose.Stacks
	d *docker.Docker
}

type stackSummary struct {
	Name    string `json:"name"`
	Running int    `json:"running"`
	Total   int    `json:"total"`
}

func (a stacksAPI) list(w http.ResponseWriter, r *http.Request) {
	names, err := a.s.List()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cs, err := a.d.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "docker: "+err.Error())
		return
	}
	out := make([]stackSummary, 0, len(names))
	for _, n := range names {
		st := stackSummary{Name: n}
		for _, c := range cs {
			if c.Project == n {
				st.Total++
				if c.State == "running" {
					st.Running++
				}
			}
		}
		out = append(out, st)
	}
	writeJSON(w, out)
}

func (a stacksAPI) get(w http.ResponseWriter, r *http.Request) {
	st, err := a.s.Get(r.PathValue("name"))
	if errors.Is(err, compose.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "stack not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, st)
}

func (a stacksAPI) save(w http.ResponseWriter, r *http.Request, create bool) {
	var st compose.Stack
	if err := readJSON(r, &st); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !create {
		st.Name = r.PathValue("name")
	}
	_, err := a.s.Get(st.Name)
	switch {
	case create && err == nil:
		writeErr(w, http.StatusConflict, "a stack with that name already exists")
		return
	case !create && errors.Is(err, compose.ErrNotFound):
		writeErr(w, http.StatusNotFound, "stack not found")
		return
	}
	err = a.s.Save(r.Context(), st, func() error {
		if _, err := SystemBackup(r.Context(), "compose"); err != nil {
			return errors.New("system backup before saving failed, nothing was changed: " + err.Error())
		}
		return nil
	})
	var ve *compose.ValidationError
	if errors.As(err, &ve) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		writeJSON(w, map[string]any{"error": ve.Output, "validation": true})
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("stack saved", "name", st.Name, "created", create)
	writeJSON(w, map[string]bool{"ok": true})
}

// ensureDown refuses rename/delete while the stack still has containers.
func (a stacksAPI) ensureDown(w http.ResponseWriter, r *http.Request, name string) bool {
	cs, err := a.d.List(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "docker: "+err.Error())
		return false
	}
	for _, c := range cs {
		if c.Project == name {
			writeErr(w, http.StatusConflict, "run “down” on this stack first")
			return false
		}
	}
	return true
}

func (a stacksAPI) rename(w http.ResponseWriter, r *http.Request) {
	old := r.PathValue("name")
	var req struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !a.ensureDown(w, r, old) {
		return
	}
	if err := a.s.Rename(old, req.Name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("stack renamed", "from", old, "to", req.Name)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a stacksAPI) delete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !a.ensureDown(w, r, name) {
		return
	}
	removed, err := a.s.Delete(name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("stack deleted", "name", name, "dir_removed", removed)
	writeJSON(w, map[string]bool{"ok": true, "dir_removed": removed})
}

// run streams the output of up/down/pull/restart as SSE events over the POST response.
func (a stacksAPI) run(w http.ResponseWriter, r *http.Request) {
	name, action := r.PathValue("name"), r.PathValue("action")
	if _, ok := compose.Actions[action]; !ok {
		writeErr(w, http.StatusNotFound, "unknown action")
		return
	}
	if _, err := a.s.Get(name); err != nil {
		writeErr(w, http.StatusNotFound, "stack not found")
		return
	}
	send, ok := sseStart(w)
	if !ok {
		return
	}
	slog.Info("stack action", "name", name, "action", action)
	err := a.s.Run(r.Context(), name, action, func(l string) { send(map[string]string{"line": l}) })
	res := map[string]any{"done": true, "ok": err == nil}
	if err != nil {
		res["error"] = err.Error()
	}
	send(res)
}
