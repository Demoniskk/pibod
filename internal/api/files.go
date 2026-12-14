package api

import (
	"errors"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"

	"pibod/internal/files"
)

type filesAPI struct{ f *files.FS }

var errNeedConfirm = errors.New("delete needs confirmation")

// fileErr maps file errors to HTTP codes without leaking host paths beyond what the user sent.
func fileErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, files.ErrOutside), errors.Is(err, files.ErrIsRoot):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, files.ErrExists):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, files.ErrBadName), errors.Is(err, files.ErrTooLarge), errors.Is(err, files.ErrNotText), errors.Is(err, errNeedConfirm):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, fs.ErrNotExist):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, fs.ErrPermission):
		writeErr(w, http.StatusForbidden, "permission denied (PiBod's user can't access this)")
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

func (a filesAPI) roots(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.f.Roots) }

func (a filesAPI) list(w http.ResponseWriter, r *http.Request) {
	entries, err := a.f.List(r.URL.Query().Get("path"))
	if err != nil {
		fileErr(w, err)
		return
	}
	writeJSON(w, entries)
}

// download serves a file with Range support. Content is sandboxed so an HTML/SVG file from the
// disk can never run script in the dashboard's origin; only images and plain text open inline.
func (a filesAPI) download(w http.ResponseWriter, r *http.Request) {
	file, info, done, err := a.f.Open(r.URL.Query().Get("path"))
	if err != nil {
		fileErr(w, err)
		return
	}
	defer done()
	name := info.Name()
	ctype := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	inline := r.URL.Query().Get("inline") == "1"
	switch {
	case inline && strings.HasPrefix(ctype, "image/") && ctype != "image/svg+xml":
	case inline:
		ctype = "text/plain; charset=utf-8"
	default:
		ctype = "application/octet-stream"
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self'; style-src 'unsafe-inline'")
	disp := "attachment"
	if inline {
		disp = "inline"
	}
	h.Set("Content-Disposition", disp+"; filename*=UTF-8''"+url.PathEscape(name))
	http.ServeContent(w, r, name, info.ModTime(), file)
}

// upload streams the raw request body into dir/name (no multipart, no size limit, no buffering).
func (a filesAPI) upload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	n, err := a.f.Upload(q.Get("path"), q.Get("name"), r.Body, q.Get("overwrite") == "1")
	if err != nil {
		fileErr(w, err)
		return
	}
	slog.Info("file uploaded", "dir", q.Get("path"), "name", q.Get("name"), "bytes", n)
	writeJSON(w, map[string]int64{"bytes": n})
}

type fileReq struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Dest    string `json:"dest"`
	Content string `json:"content"`
	Confirm bool   `json:"confirm"`
}

func (a filesAPI) op(fn func(fileReq) error, logMsg string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req fileReq
		if err := readJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := fn(req); err != nil {
			fileErr(w, err)
			return
		}
		slog.Info(logMsg, "path", req.Path, "name", req.Name, "dest", req.Dest)
		writeJSON(w, map[string]bool{"ok": true})
	}
}

func (a filesAPI) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/files/roots", a.roots)
	mux.HandleFunc("GET /api/files/list", a.list)
	mux.HandleFunc("GET /api/files/download", a.download)
	mux.HandleFunc("POST /api/files/upload", a.upload)
	mux.HandleFunc("GET /api/files/text", func(w http.ResponseWriter, r *http.Request) {
		txt, err := a.f.ReadText(r.URL.Query().Get("path"))
		if err != nil {
			fileErr(w, err)
			return
		}
		writeJSON(w, map[string]string{"content": txt})
	})
	mux.HandleFunc("PUT /api/files/text", a.op(func(q fileReq) error { return a.f.WriteText(q.Path, q.Content) }, "file edited"))
	mux.HandleFunc("POST /api/files/mkdir", a.op(func(q fileReq) error { return a.f.Mkdir(q.Path, q.Name) }, "folder created"))
	mux.HandleFunc("POST /api/files/rename", a.op(func(q fileReq) error { return a.f.Rename(q.Path, q.Name) }, "file renamed"))
	mux.HandleFunc("POST /api/files/move", a.op(func(q fileReq) error { return a.f.Move(q.Path, q.Dest) }, "file moved"))
	mux.HandleFunc("POST /api/files/delete", a.op(func(q fileReq) error {
		if !q.Confirm {
			return errNeedConfirm
		}
		return a.f.Delete(q.Path)
	}, "file deleted"))
}
