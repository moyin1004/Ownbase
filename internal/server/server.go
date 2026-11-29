package server

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"

	"ownbase/internal/engine"
)

//go:embed web/*
var web embed.FS

func Handler(e *engine.Engine) http.Handler {
	static, _ := fs.Sub(web, "web")
	return workspaceHandler(e, static)
}

func workspaceHandler(e *engine.Engine, static fs.FS) http.Handler {
	mux := http.NewServeMux()
	files := http.FileServer(http.FS(static))
	mux.HandleFunc("GET /assets/{hash}", func(w http.ResponseWriter, r *http.Request) {
		if info, err := fs.Stat(static, "assets/"+r.PathValue("hash")); err == nil && !info.IsDir() {
			files.ServeHTTP(w, r)
			return
		}
		serveAsset(e, w, r)
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) { v, err := e.State(); respond(w, v, err) })
	mux.HandleFunc("GET /api/collections/{id}/views", func(w http.ResponseWriter, r *http.Request) {
		v, err := e.SavedViews(r.Context(), r.PathValue("id"))
		respond(w, v, err)
	})
	mux.HandleFunc("GET /api/collections/{id}/views/{view}", func(w http.ResponseWriter, r *http.Request) {
		v, err := e.PreviewSavedView(r.Context(), r.PathValue("id"), r.PathValue("view"))
		respond(w, v, err)
	})
	mux.HandleFunc("POST /api/collections", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name string `json:"name"`
		}
		if !decode(w, r, &in) {
			return
		}
		v, err := e.CreateCollection(in.Name)
		respond(w, v, err)
	})
	mux.HandleFunc("POST /api/fields", func(w http.ResponseWriter, r *http.Request) {
		var in engine.Field
		if !decode(w, r, &in) {
			return
		}
		v, err := e.SaveField(in)
		respond(w, v, err)
	})
	mux.HandleFunc("DELETE /api/fields/{id}", func(w http.ResponseWriter, r *http.Request) {
		respond(w, map[string]bool{"ok": true}, e.DeleteField(r.PathValue("id")))
	})
	mux.HandleFunc("POST /api/records", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			CollectionID string `json:"collectionId"`
			Title        string `json:"title"`
		}
		if !decode(w, r, &in) {
			return
		}
		v, err := e.CreateRecord(in.CollectionID, in.Title)
		respond(w, v, err)
	})
	mux.HandleFunc("PUT /api/records/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Title  string `json:"title"`
			NoteID string `json:"noteId"`
		}
		if !decode(w, r, &in) {
			return
		}
		respond(w, map[string]bool{"ok": true}, e.SaveRecord(r.PathValue("id"), in.Title, in.NoteID))
	})
	mux.HandleFunc("DELETE /api/records/{id}", func(w http.ResponseWriter, r *http.Request) {
		respond(w, map[string]bool{"ok": true}, e.DeleteRecord(r.PathValue("id")))
	})
	mux.HandleFunc("PUT /api/records/{id}/values/{field}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Value any `json:"value"`
		}
		if !decode(w, r, &in) {
			return
		}
		respond(w, map[string]bool{"ok": true}, e.SetValue(r.PathValue("id"), r.PathValue("field"), in.Value))
	})
	mux.HandleFunc("POST /api/notes", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Title string `json:"title"`
			Body  string `json:"body"`
		}
		if !decode(w, r, &in) {
			return
		}
		v, err := e.CreateNote(in.Title, in.Body)
		respond(w, v, err)
	})
	mux.HandleFunc("GET /api/notes/{id}", func(w http.ResponseWriter, r *http.Request) { v, err := e.Note(r.PathValue("id")); respond(w, v, err) })
	mux.HandleFunc("PUT /api/notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Title string `json:"title"`
			Body  string `json:"body"`
			Hash  string `json:"hash"`
		}
		if !decode(w, r, &in) {
			return
		}
		v, err := e.SaveNote(r.PathValue("id"), in.Title, in.Body, in.Hash)
		respond(w, v, err)
	})
	mux.HandleFunc("PUT /api/notes/{id}/blocks", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Hash   string         `json:"hash"`
			Blocks []engine.Block `json:"blocks"`
		}
		if !decode(w, r, &in) {
			return
		}
		v, err := e.EditBlocks(r.PathValue("id"), in.Hash, in.Blocks)
		respond(w, v, err)
	})
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			if _, err := fs.Stat(static, "index.html"); err != nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = io.WriteString(w, "<!doctype html><html lang=\"zh-CN\"><meta charset=\"utf-8\"><title>Ownbase</title><h1>Ownbase</h1><p>请先在 web/ 运行 npm ci 和 npm run build，再重新构建 Go 应用。</p></html>")
				return
			}
		}
		files.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Ant Design and CodeMirror inject scoped styles; scripts remain self-only.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("Cache-Control", "no-store")
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "仅允许本机访问", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Scheme != "http" || u.Host != r.Host {
				http.Error(w, "跨来源请求被拒绝", http.StatusForbidden)
				return
			}
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			if strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				http.Error(w, "需要 application/json", http.StatusUnsupportedMediaType)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 5<<20)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		respond(w, nil, err)
		return false
	}
	if err := d.Decode(new(any)); err != io.EOF {
		respond(w, nil, errors.New("请求只能包含一个 JSON 对象"))
		return false
	}
	return true
}

func respond(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, engine.ErrNotFound) {
			code = http.StatusNotFound
		}
		if errors.Is(err, engine.ErrConflict) {
			code = http.StatusConflict
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

func serveAsset(e *engine.Engine, w http.ResponseWriter, r *http.Request) {
	hash := r.PathValue("hash")
	f, err := e.OpenAsset(hash)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	head := make([]byte, 512)
	n, err := f.Read(head)
	if err != nil && err != io.EOF {
		http.Error(w, "无法读取附件", http.StatusInternalServerError)
		return
	}
	kind := http.DetectContentType(head[:n])
	switch kind {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp":
		w.Header().Set("Content-Type", kind)
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename="+hash)
	}
	http.ServeContent(w, r, hash, info.ModTime(), f)
}
