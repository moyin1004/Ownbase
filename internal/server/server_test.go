package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"ownbase/internal/engine"
)

func TestLocalAPIAndOriginProtection(t *testing.T) {
	e, err := engine.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	handler := Handler(e)
	request := func(method, path, body, origin, host string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if host != "" {
			req.Host = host
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	w := request("POST", "/api/collections", `{"name":"测试"}`, "http://127.0.0.1:8080", "")
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	var c engine.Collection
	if err = json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	w = request("POST", "/api/records", `{"collectionId":"`+c.ID+`","title":"记录"}`, "", "")
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	w = request("GET", "/api/state", "", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "记录") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = request("POST", "/api/collections", `{"name":"攻击"}`, "https://evil.example", ""); w.Code != 403 {
		t.Fatal("cross-origin write allowed")
	}
	if w = request("GET", "/api/state", "", "", "evil.example:8080"); w.Code != 403 {
		t.Fatal("DNS rebinding host allowed")
	}
	if w = request("POST", "/api/collections", `{"name":"a"} {"name":"b"}`, "", ""); w.Code != 400 {
		t.Fatal("multiple JSON objects allowed")
	}
	if w = request("POST", "/api/collections", `{"name":"a","unknown":true}`, "", ""); w.Code != 400 {
		t.Fatal("unknown input allowed")
	}
	if w = request("GET", "/", "", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Ownbase") {
		t.Fatal("embedded UI did not load")
	}
}

func TestEmbeddedBundlesAndImportedAttachmentsShareAssetPrefix(t *testing.T) {
	root := t.TempDir()
	e, err := engine.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	hash := strings.Repeat("a", 64)
	dir := filepath.Join(root, "assets")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, hash), []byte("saved attachment"), 0600); err != nil {
		t.Fatal(err)
	}
	app := workspaceHandler(e, fstest.MapFS{
		"assets/view-bundle.js":  &fstest.MapFile{Data: []byte("console.log('loaded');")},
		"assets/view-bundle.css": &fstest.MapFile{Data: []byte("body { margin: 0; }")},
	})
	for _, route := range []struct {
		path, content string
		status        int
	}{
		{"/assets/view-bundle.js", "console.log", 200},
		{"/assets/view-bundle.css", "margin", 200},
		{"/assets/" + hash, "saved attachment", 200},
		{"/assets/missing.js", "", 404},
	} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+route.path, nil))
		if w.Code != route.status || !strings.Contains(w.Body.String(), route.content) {
			t.Fatalf("%s returned %d: %s", route.path, w.Code, w.Body.String())
		}
	}
}
