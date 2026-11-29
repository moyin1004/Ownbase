package notion

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestProjectKnownRowWhenPageUnavailableAndExcludeTemplate(t *testing.T) {
	source := strings.Repeat("a", 32)
	row := strings.Repeat("b", 32)
	template := strings.Repeat("c", 32)
	data := capturedData{responses: make(map[captureTask]capturedResponse)}
	put := func(kind, id, raw string) {
		data.responses[captureTask{kind: kind, id: id}] = capturedResponse{
			read: CaptureRead{Complete: true},
			data: []json.RawMessage{json.RawMessage(raw)},
		}
	}
	put("data_source", source, fmt.Sprintf(`{"object":"data_source","id":%q,"properties":{}}`, source))
	put("rows", source, fmt.Sprintf(`{"object":"list","results":[{"object":"page","id":%q,"parent":{"data_source_id":%q},"properties":{}}]}`, row, source))
	put("templates", source, fmt.Sprintf(`{"templates":[{"id":%q}]}`, template))
	put("page", template, fmt.Sprintf(`{"object":"page","id":%q,"parent":{"data_source_id":%q},"properties":{}}`, template, source))
	seed, err := projectCapture(context.Background(), &data)
	if err != nil {
		t.Fatal(err)
	}
	if len(seed.Records) != 1 || seed.Records[0].ID != row || len(seed.Notes) != 2 {
		t.Fatalf("invalid backup projection: %v, %d notes", seed.Records, len(seed.Notes))
	}
	want := false
	for _, object := range seed.Objects {
		want = want || object.Kind == "template" && object.ID == template
	}
	if !want {
		t.Fatal("template origin was not archived")
	}
}
