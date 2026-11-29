package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"ownbase/internal/engine"
)

func TestImportedViewFiltersSortsAndSignalsUnknownRows(t *testing.T) {
	e, err := engine.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	const collection = "aabbccddaabbccddaabbccddaabbccdd"
	const sourceID = "aabbccdd-aabb-ccdd-aabb-ccddaabbccdd"
	seed := engine.NotionSeed{
		Collections: []engine.Collection{{ID: collection, Name: "待办"}},
		Fields: []engine.Field{
			{ID: "status", CollectionID: collection, Name: "状态", Kind: "text"},
			{ID: "time", CollectionID: collection, Name: "到期", Kind: "text"},
			{ID: "formula", CollectionID: collection, Name: "完成", Kind: "text"},
		},
	}
	archive := func(kind, id, payload string) {
		seed.Objects = append(seed.Objects, engine.ImportedObject{ID: id, Kind: kind, JSON: json.RawMessage(payload)})
	}
	archive("field", "status", `{"id":"s%3At","type":"status","status":{"options":[{"id":"progress","name":"进行中"},{"id":"waiting","name":"等待"},{"id":"closed","name":"完成"}],"groups":[{"name":"未完成","option_ids":["progress","waiting"]}]}}`)
	archive("field", "time", `{"id":"date","type":"date","date":{}}`)
	archive("field", "formula", `{"id":"formula","type":"formula","formula":{}}`)
	archive("view", "active", `{"data_source_id":"`+sourceID+`","name":"未完成","type":"table",
		"filter":{"and":[{"property":"s:t","status":{"equals":"未完成"}},{"property":"完成","formula":{"checkbox":{"equals":false}}}]},
		"sorts":[{"property":"date","direction":"descending"},{"property":"s%3At","direction":"ascending"}],
		"configuration":{"properties":[{"property_id":"date","visible":true,"width":180},{"property_id":"s%3At","visible":true},{"property_id":"formula","visible":false}]}}`)
	archive("view", "relative", `{"data_source_id":"`+sourceID+`","name":"今天","type":"table","filter":{"property":"date","date":{"equals":"today"}}}`)
	add := func(id, option, status, date string, archived bool, formulaValue bool, known bool) {
		seed.Records = append(seed.Records, engine.Record{ID: id, CollectionID: collection, Title: id})
		page := `{"is_archived":false}`
		if archived {
			page = `{"is_archived":true}`
		}
		archive("page", id, page)
		for field, value := range map[string]string{
			"status": `{"id":"` + option + `","name":"` + status + `"}`,
			"time":   `{"start":"` + date + `"}`,
		} {
			seed.Cells = append(seed.Cells, engine.ImportedCell{RecordID: id, FieldID: field, Status: "captured", Source: json.RawMessage(value)})
		}
		raw, _ := json.Marshal(map[string]any{"type": "boolean", "boolean": formulaValue})
		flag := "captured"
		if !known {
			flag = "incomplete"
		}
		seed.Cells = append(seed.Cells, engine.ImportedCell{RecordID: id, FieldID: "formula", Status: flag, Source: raw})
	}
	add("old", "progress", "进行中", "2026-08-30", false, false, true)
	add("new-waiting", "waiting", "等待", "2026-09-01", false, false, true)
	add("new-progress", "progress", "进行中", "2026-09-01", false, false, true)
	add("archived", "progress", "进行中", "2026-11-01", true, false, true)
	add("finished", "progress", "进行中", "2026-11-01", false, true, true)
	add("unknown", "progress", "进行中", "2026-11-01", false, false, false)
	add("rejected", "closed", "完成", "2026-11-01", false, false, false)
	if err := e.SeedNotion(seed); err != nil {
		t.Fatal(err)
	}
	app := Handler(e)
	get := func(path string, into any) int {
		t.Helper()
		res := httptest.NewRecorder()
		app.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/collections/"+path, nil))
		if err := json.Unmarshal(res.Body.Bytes(), into); err != nil {
			t.Fatal(err, res.Body.String())
		}
		return res.Code
	}
	var list []engine.SavedView
	if status := get(collection+"/views", &list); status != 200 || len(list) != 2 {
		t.Fatalf("invalid saved-view list: %d %#v", status, list)
	}
	var preview engine.ViewPreview
	if status := get(collection+"/views/active", &preview); status != 200 || preview.Unavailable != "" ||
		preview.UnknownRows != 1 || !slices.Equal(preview.Records, []string{"new-progress", "new-waiting", "old"}) ||
		len(preview.Columns) != 2 || preview.Columns[0].FieldID != "time" || preview.Columns[0].Width != 180 {
		t.Fatalf("invalid preview: %d %#v", status, preview)
	}
	preview = engine.ViewPreview{}
	if status := get(collection+"/views/relative", &preview); status != 200 || preview.Unavailable == "" || len(preview.Records) != 0 {
		t.Fatalf("unsupported date was treated as an empty view: %d %#v", status, preview)
	}
	var result map[string]string
	if status := get("other/views/active", &result); status != 404 {
		t.Fatalf("cross-collection view returned %d", status)
	}
}
