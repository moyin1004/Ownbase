package notion

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestRollupShowOriginalCollectsEveryPage(t *testing.T) {
	archive := capturedData{responses: map[captureTask]capturedResponse{
		{kind: "property", id: "page", property: "roll"}: {
			read: CaptureRead{Complete: true},
			data: []json.RawMessage{
				json.RawMessage(rollupPage(true, "next", "a")),
				json.RawMessage(rollupPage(false, "", "b")),
			},
		},
	}}
	source, status := archive.propertyValue("page", property{ID: "roll", Kind: "rollup"})
	want := `{"array":[{"number":7,"type":"number"},{"number":7,"type":"number"}],"function":"show_original","type":"array"}`
	if status != "captured" || string(source) != want {
		t.Fatalf("incorrect rollup result: %s %s", status, source)
	}
}

func rollupPage(more bool, next, targetID string) string {
	return fmt.Sprintf(`{
		"object":"list","type":"property_item","has_more":%t,"next_cursor":%q,
		"results":[{"object":"property_item","id":%q,"type":"number","number":7}],
		"property_item":{"id":"roll","type":"rollup","rollup":{"function":"show_original","type":"array","array":[]}}
	}`, more, next, targetID)
}
