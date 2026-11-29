package notion

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ownbase/internal/engine"
)

func TestCapturePaginationDependenciesAndAttachmentBytes(t *testing.T) {
	source := strings.Repeat("a", 32)
	row := strings.Repeat("b", 32)
	target := strings.Repeat("c", 32)
	nested := strings.Repeat("d", 32)
	view := strings.Repeat("e", 32)
	targetSource := strings.Repeat("f", 32)
	token := "capture-test-token"
	asset := "https://prod-files-secure.s3.us-west-2.amazonaws.com/example/image.png?X-Amz-Signature=temporary"
	calls := map[string]int{}
	list := func(results string) string {
		return `{"object":"list","has_more":false,"next_cursor":null,"results":[` + results + `]}`
	}
	client, _ := NewClient(token)
	client.http = testHTTP(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		calls[path]++
		if r.Host == "prod-files-secure.s3.us-west-2.amazonaws.com" {
			if r.Header.Get("Authorization") != "" || r.Header.Get("Notion-Version") != "" {
				t.Error("API credentials sent on attachment request")
			}
			w.Header().Set("Content-Type", "image/png")
			fmt.Fprint(w, "attachment bytes")
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("API request missing expected credentials")
		}
		if r.Method == "POST" && !strings.HasSuffix(path, "/query") {
			t.Errorf("unexpected POST %s", path)
		}
		var response string
		switch path {
		case "/v1/data_sources/" + source:
			response = fmt.Sprintf(`{"object":"data_source","id":%q,"properties":{"Relation":{"id":"a%%2Fb","type":"relation","relation":{"data_source_id":%q}},"Formula":{"id":"calc","type":"formula","formula":{"expression":"1+2"}},"Status":{"id":"status","type":"status","status":{"options":[{"id":"option-id","name":"进行中"}],"groups":[{"id":"group-id","option_ids":["option-id"]}]}},"Period":{"id":"date","type":"date","date":{}},"Amount":{"id":"number","type":"number","number":{}},"Empty":{"id":"empty","type":"number","number":{}},"Unavailable":{"id":"missing","type":"number","number":{}}}}`, source, targetSource)
		case "/v1/data_sources/" + targetSource:
			response = fmt.Sprintf(`{"object":"data_source","id":%q,"properties":{}}`, targetSource)
		case "/v1/data_sources/" + source + "/query":
			var args map[string]any
			if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
				t.Fatal(err)
			}
			if args["archive_status"] == "archived" {
				response = list("")
			} else if args["start_cursor"] == nil {
				response = fmt.Sprintf(`{"object":"list","has_more":true,"next_cursor":"rows-2","results":[{"object":"page","id":%q}]}`, row)
			} else {
				if args["start_cursor"] != "rows-2" {
					t.Errorf("wrong cursor: %v", args["start_cursor"])
				}
				response = list("")
			}
		case "/v1/pages/" + row:
			response = fmt.Sprintf(`{"object":"page","id":%q,"parent":{"data_source_id":%q},"properties":{"Relation":{"id":"a%%2Fb","type":"relation","relation":[]},"Formula":{"id":"calc","type":"formula","formula":{"type":"number","number":3}},"Status":{"id":"status","type":"status","status":{"id":"option-id","name":"进行中"}},"Period":{"id":"date","type":"date","date":{"start":"2026-11-28T09:30:00+08:00","end":"2026-11-30T09:30:00+08:00","time_zone":"Asia/Shanghai"}},"Amount":{"id":"number","type":"number","number":9007199254740993},"Empty":{"id":"empty","type":"number","number":null}},"integer":9007199254740993,"icon":{"type":"file","file":{"url":%q}}}`, row, source, asset)
		case "/v1/pages/" + row + "/properties/a%2Fb":
			if r.URL.Query().Get("start_cursor") == "" {
				response = `{"object":"list","has_more":true,"next_cursor":"property-2","results":[]}`
			} else {
				response = list(fmt.Sprintf(`{"object":"property_item","id":"a%%2Fb","type":"relation","relation":{"id":%q}}`, target))
			}
		case "/v1/pages/" + row + "/properties/calc":
			response = `{"object":"property_item","id":"calc","type":"formula","formula":{"type":"number","number":3}}`
		case "/v1/pages/" + target:
			response = fmt.Sprintf(`{"object":"page","id":%q,"parent":{"data_source_id":%q},"properties":{}}`, target, targetSource)
		case "/v1/blocks/" + row + "/children":
			response = list(fmt.Sprintf(`{"object":"block","id":%q,"type":"toggle","has_children":true}`, nested))
		case "/v1/blocks/" + nested + "/children":
			response = list(fmt.Sprintf(`{"object":"block","id":%q,"type":"image","image":{"type":"file","file":{"url":%q}}}`, strings.Repeat("1", 32), asset))
		case "/v1/views":
			response = list(fmt.Sprintf(`{"object":"view","id":%q}`, view))
		case "/v1/views/" + view:
			response = fmt.Sprintf(`{"object":"view","id":%q,"configuration":{"type":"table"}}`, view)
		default:
			if strings.HasSuffix(path, "/templates") {
				response = `{"templates":[],"has_more":false,"next_cursor":null}`
			} else {
				response = list("")
			}
		}
		fmt.Fprint(w, response)
	})

	out := filepath.Join(t.TempDir(), "capture")
	report, err := client.Capture(context.Background(), CaptureScope{Sources: []string{source}}, out)
	if err != nil {
		t.Fatal(err, report.Issues, report.Reads)
	}
	if report.LosslessVerified || report.FinishedAt.IsZero() || len(report.Attachments) != 1 {
		t.Fatal("incorrect capture report")
	}
	attachment := report.Attachments[0]
	if attachment.Disposition != "captured" || len(attachment.References) != 2 || calls["/example/image.png"] != 1 {
		t.Fatalf("attachment did not track and deduplicate references: %#v", attachment)
	}
	for _, path := range []string{"/v1/pages/" + target, "/v1/blocks/" + nested + "/children", "/v1/views/" + view} {
		if calls[path] != 1 {
			t.Fatalf("dependency %s requested %d times", path, calls[path])
		}
	}
	if calls["/v1/data_sources/"+source+"/query"] != 3 || calls["/v1/pages/"+row+"/properties/a%2Fb"] != 2 {
		t.Fatal("row or property pagination did not complete")
	}
	for _, read := range report.Reads {
		for _, file := range read.Files {
			data, err := os.ReadFile(filepath.Join(out, file.Path))
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != file.SHA256 {
				t.Fatalf("archive %s missing or differs from recorded hash: %v", file.Path, err)
			}
			if strings.Contains(string(data), "X-Amz-Signature") || strings.Contains(string(data), token) {
				t.Fatal("credentials leaked into archive")
			}
			if read.Kind == "page" && read.ID == row && !strings.Contains(string(data), "9007199254740993") {
				t.Fatal("JSON numeric precision lost")
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(out, attachment.File.Path))
	if err != nil || string(data) != "attachment bytes" || fmt.Sprintf("%x", sha256.Sum256(data)) != attachment.File.SHA256 {
		t.Fatal("attachment bytes or hash differ", err)
	}
	if _, err := client.Capture(context.Background(), CaptureScope{Sources: []string{source}}, out); err == nil {
		t.Fatal("existing archive was eligible for overwrite")
	}
	resumeDir := filepath.Join(t.TempDir(), "resumed-capture")
	replayed, err := client.Resume(context.Background(), out, resumeDir)
	if err != nil || len(replayed.Reads) != len(report.Reads) || len(replayed.Attachments) != 1 ||
		len(replayed.Attachments[0].References) != 2 || calls["/v1/comments"] != 0 {
		t.Fatalf("invalid archived replay: %v", err)
	}
	if calls["/v1/data_sources/"+source+"/query"] != 3 || calls["/example/image.png"] != 1 {
		t.Fatal("resuming repeated a validated source or attachment request")
	}
	destination := filepath.Join(t.TempDir(), "workspace")
	imported, err := Import(context.Background(), out, destination)
	if err != nil {
		t.Fatal(err)
	}
	if imported.Notes != 2 || imported.Records != 2 || imported.Relations != 1 || imported.Attachments != 1 || imported.LosslessVerified {
		t.Fatalf("incorrect import report: %#v", imported)
	}
	workspace, err := engine.Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer workspace.Close()
	state, err := workspace.State()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Edges) != 1 || state.Edges[0].SourceID != row || state.Edges[0].TargetID != target {
		t.Fatalf("wrong stored relations: %#v", state.Edges)
	}
	got := map[string]engine.Cell{}
	for _, field := range state.Fields {
		got[field.Name] = state.Cells[row][field.ID]
	}
	for name, expected := range map[string]string{
		"Formula": "3", "Status": `"进行中"`, "Amount": `"9007199254740993"`, "Empty": "null",
		"Period": `"2026-11-28T09:30:00+08:00 → 2026-11-30T09:30:00+08:00 (Asia/Shanghai)"`,
	} {
		raw, err := json.Marshal(got[name].Value)
		if err != nil || string(raw) != expected || got[name].SourceStatus != "captured" || got[name].Error != "" {
			t.Fatalf("wrong %s projection: %s, %#v, %v", name, raw, got[name], err)
		}
	}
	if got["Unavailable"].SourceStatus != "missing" || got["Unavailable"].Error == "" {
		t.Fatal("missing value silently became an empty cell")
	}
	note, err := workspace.Note(row)
	if err != nil || !note.ReadOnly || !strings.Contains(note.Body, nested) || !strings.Contains(note.Body, "../assets/"+attachment.File.SHA256) {
		t.Fatalf("wrong nested page or attachment projection: %#v, %v", note, err)
	}
	if _, err = workspace.SaveNote(row, "override", "", note.Hash); err == nil {
		t.Fatal("unsupported source block was writable")
	}
	plain, err := workspace.Note(target)
	if err != nil {
		t.Fatal(err)
	}
	// Audit the initial workspace before making a legitimate local edit.
	if err := workspace.Close(); err != nil {
		t.Fatal(err)
	}
	audit, err := Audit(context.Background(), out, destination)
	if err != nil || !audit.ProjectionMatches || audit.LosslessVerified || audit.Projection.Checked["attachment"] != 1 {
		t.Fatalf("initial audit failed: %#v, %v", audit, err)
	}
	if len(audit.FormulaChecks) != 1 || audit.FormulaChecks[0].Matched != 1 {
		t.Fatalf("audited formula result did not match: %#v", audit.FormulaChecks)
	}
	workspace, err = engine.Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer workspace.Close()

	if _, err = workspace.SaveNote(target, "本地修改", "本地正文", plain.Hash); err != nil {
		t.Fatal(err)
	}
	reused, err := Import(context.Background(), out, destination)
	if err != nil || !reused.Reused {
		t.Fatalf("same capture could not safely be reused: %#v, %v", reused, err)
	}
	plain, err = workspace.Note(target)
	if err != nil || plain.Title != "本地修改" || !strings.Contains(plain.Body, "本地正文") {
		t.Fatal("re-import overwrote a local edit", err)
	}
	restoredAsset, err := os.ReadFile(filepath.Join(destination, attachment.File.Path))
	if err != nil || string(restoredAsset) != "attachment bytes" {
		t.Fatal("imported attachment differs", err)
	}
	// Exercise the full capture → import → backup → offline restore path.
	before, err := workspace.State()
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.Close(); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "workspace.zip")
	manifest, err := engine.Backup(context.Background(), destination, backup)
	if err != nil {
		t.Fatal(err)
	}
	recovered := filepath.Join(t.TempDir(), "recovered")
	if _, err := engine.Restore(context.Background(), backup, recovered); err != nil {
		t.Fatal(err)
	}
	for _, entry := range manifest.Entries {
		if strings.HasPrefix(entry.Path, "database/") {
			continue
		}
		original, originalErr := os.ReadFile(filepath.Join(destination, entry.Path))
		restored, restoredErr := os.ReadFile(filepath.Join(recovered, entry.Path))
		if originalErr != nil || restoredErr != nil || !bytes.Equal(original, restored) {
			t.Fatalf("restore altered %s", entry.Path)
		}
	}
	resumed, err := engine.Open(recovered)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	after, err := resumed.State()
	if err != nil {
		t.Fatal(err)
	}
	beforeJSON, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	afterJSON, err := json.Marshal(after)
	if err != nil || !bytes.Equal(beforeJSON, afterJSON) {
		t.Fatalf("workspace state differs after offline restore: %v", err)
	}
	// Compare logical database exports too. They include source schema and
	// typed property JSON that the current state endpoint does not expose.
	if err := resumed.Close(); err != nil {
		t.Fatal(err)
	}
	newBackup := filepath.Join(t.TempDir(), "restored.zip")
	roundTrip, err := engine.Backup(context.Background(), recovered, newBackup)
	if err != nil {
		t.Fatal(err)
	}
	expectedManifest, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	actualManifest, err := json.Marshal(roundTrip)
	if err != nil || !bytes.Equal(expectedManifest, actualManifest) {
		t.Fatalf("restored source snapshots or database export differs: %v", err)
	}
	// A real audit should catch a local author edit and an equal-count
	// database value change without modifying either workspace.
	handle, err := sql.Open("sqlite", filepath.Join(recovered, "ownbase.db"))
	if err != nil {
		t.Fatal(err)
	}
	fieldID := stableID("notion-field", source, "calc")
	update, err := handle.Exec("UPDATE notion_cells SET display_json='4' WHERE record_id=? AND field_id=?", row, fieldID)
	if err != nil {
		t.Fatal(err)
	}
	affected, err := update.RowsAffected()
	if err != nil || handle.Close() != nil || affected != 1 {
		t.Fatal("failed to change existing value")
	}
	audit, err = Audit(context.Background(), out, recovered)
	if err != nil || audit.ProjectionMatches || audit.LosslessVerified {
		t.Fatalf("audit accepted changed workspace: %#v, %v", audit, err)
	}
	diffs := audit.Projection.Differences
	if len(diffs) != 2 || diffs[0].Kind != "source_cell" || len(diffs[0].Fields) != 1 ||
		diffs[0].Fields[0] != "display_json" || diffs[1].Kind != "note" {
		t.Fatalf("unexpected differences: %#v", diffs)
	}

	if err = os.WriteFile(filepath.Join(out, attachment.File.Path), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	badDestination := filepath.Join(t.TempDir(), "damaged")
	if _, err = Import(context.Background(), out, badDestination); err == nil {
		t.Fatal("corrupt capture was imported")
	}
	if _, err = os.Stat(badDestination); !os.IsNotExist(err) {
		t.Fatal("failed import published a workspace")
	}
}

func TestCaptureReportsTruncationCursorAndPermissionFailures(t *testing.T) {
	id := strings.Repeat("a", 32)
	for _, scenario := range []struct{ name, want string }{
		{"cap", "query_result_limit_reached"},
		{"cursor", "游标缺失或重复"},
		{"duplicate row", "分页返回重复对象"},
		{"permission", "HTTP 403"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			client, _ := NewClient("test-token")
			client.http = testHTTP(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/v1/data_sources/"+id:
					fmt.Fprintf(w, `{"object":"data_source","id":%q,"properties":{}}`, id)
				case strings.HasSuffix(r.URL.Path, "/query"):
					switch scenario.name {
					case "cap":
						fmt.Fprint(w, `{"object":"list","has_more":false,"results":[],"request_status":{"type":"incomplete","incomplete_reason":"query_result_limit_reached"}}`)
					case "cursor":
						fmt.Fprint(w, `{"object":"list","has_more":true,"results":[],"next_cursor":"same"}`)
					case "duplicate row":
						id := strings.Repeat("b", 32)
						fmt.Fprintf(w, `{"object":"list","has_more":false,"results":[{"object":"page","id":%q},{"object":"page","id":%q}]}`, id, id)
					case "permission":
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"code":"restricted_resource"}`)
					}
				case strings.HasSuffix(r.URL.Path, "/templates"):
					fmt.Fprint(w, `{"templates":[],"has_more":false}`)
				default:
					fmt.Fprint(w, `{"object":"list","has_more":false,"results":[]}`)
				}
			})
			out := filepath.Join(t.TempDir(), "capture")
			report, err := client.Capture(context.Background(), CaptureScope{Sources: []string{id}}, out)
			if err == nil || report.LosslessVerified {
				t.Fatal("incomplete capture reported success")
			}
			bytes, readErr := os.ReadFile(filepath.Join(out, "report.json"))
			if readErr != nil || !strings.Contains(string(bytes), scenario.want) {
				t.Fatalf("failure was not recorded in report: %v", readErr)
			}
		})
	}
}

func TestCaptureDetectsPageChangeDuringRead(t *testing.T) {
	id := strings.Repeat("a", 32)
	client, _ := NewClient("test-token")
	client.http = testHTTP(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/search":
			fmt.Fprintf(w, `{"object":"list","has_more":false,"results":[{"object":"page","id":%q,"last_edited_time":"2026-11-28T06:10:00Z"}]}`, id)
		case "/v1/pages/" + id:
			fmt.Fprintf(w, `{"object":"page","id":%q,"last_edited_time":"2026-11-28T06:15:00Z","properties":{}}`, id)
		default:
			fmt.Fprint(w, `{"object":"list","has_more":false,"results":[]}`)
		}
	})
	report, err := client.Capture(context.Background(), CaptureScope{Discover: true}, filepath.Join(t.TempDir(), "capture"))
	if err == nil || len(report.Issues) != 1 || report.Issues[0].SourceID != id || !strings.Contains(report.Issues[0].Message, "编辑时间") {
		t.Fatalf("page revision difference went unnoticed: %v, %#v", err, report)
	}
}
