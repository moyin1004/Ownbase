package notion

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type handlerTransport struct{ handler http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	t.handler.ServeHTTP(w, r)
	return w.Result(), nil
}
func testHTTP(handler http.HandlerFunc) *http.Client {
	return &http.Client{Transport: handlerTransport{handler: handler}}
}

func TestPreflightPreservesDefinitionsAndRedactsSecrets(t *testing.T) {
	id := strings.Repeat("a", 32)
	token := "secret-test-token"
	attempt := 0
	httpClient := testHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt++
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Notion-Version") != APIVersion {
			t.Error("wrong read-only request or headers")
		}
		if attempt == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "data_source", "id": id, "icon": map[string]any{"url": "https://files.example/image.png?X-Amz-Signature=temporary&X-Amz-Security-Token=temp&x-id=GetObject"}, "properties": map[string]any{"进度": map[string]any{"type": "formula", "formula": map[string]any{"expression": "1 + 2"}}, "关联": map[string]any{"type": "relation"}}, "sentinel": token})
	}))
	c, err := NewClient(token)
	if err != nil {
		t.Fatal(err)
	}
	c.http = httpClient
	c.wait = func(context.Context, time.Duration) error { return nil }
	out := t.TempDir()
	report, err := c.Preflight(context.Background(), []string{id}, out)
	if err != nil {
		t.Fatal(err)
	}
	if report.LosslessVerified || report.Scope != "schemas_only" || len(report.Sources) != 1 || report.Sources[0].FormulaDefinitions != 1 {
		t.Fatalf("wrong report: %#v", report)
	}
	data, err := os.ReadFile(filepath.Join(out, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), token) || strings.Contains(string(data), "X-Amz-") {
		t.Fatal("credentials leaked to archive")
	}
	if !strings.Contains(string(data), "1 + 2") {
		t.Fatal("formula source was lost")
	}
	if attempt != 2 {
		t.Fatal("rate limit was not retried")
	}
}

func TestPreflightFailsClosedOnMissingPermissionAndWrongObject(t *testing.T) {
	id := strings.Repeat("b", 32)
	for name, status := range map[string]int{"permission": 403, "wrong object": 200} {
		t.Run(name, func(t *testing.T) {
			httpClient := testHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"object":"page","id":"wrong","code":"restricted_resource"}`))
			}))
			c, _ := NewClient("test-token")
			c.http = httpClient
			report, err := c.Preflight(context.Background(), []string{id}, t.TempDir())
			if err == nil || len(report.Issues) != 1 || len(report.Sources) != 0 || report.LosslessVerified {
				t.Fatal("partial read falsely succeeded")
			}
		})
	}
	c, _ := NewClient("test-token")
	if _, err := c.DataSource(context.Background(), "../../users"); err == nil {
		t.Fatal("invalid source ID accepted")
	}
}
