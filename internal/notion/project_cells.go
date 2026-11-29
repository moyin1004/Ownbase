package notion

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"ownbase/internal/engine"
)

func (c *capturedData) propertyValue(pageID string, prop property) (json.RawMessage, string) {
	switch prop.Kind {
	case "title", "rich_text", "people", "relation", "formula", "rollup":
	default:
		if len(prop.Value) == 0 {
			return nil, "missing"
		}
		return prop.Value, "captured"
	}

	key := captureTask{kind: "property", id: pageID, property: canonicalPropertyID(prop.ID)}
	response, ok := c.responses[key]
	if !ok || !response.read.Complete || len(response.data) == 0 {
		return prop.Value, "incomplete"
	}
	values := make([]json.RawMessage, 0)
	for i, raw := range response.data {
		var envelope struct {
			Object       string            `json:"object"`
			Results      []json.RawMessage `json:"results"`
			HasMore      *bool             `json:"has_more"`
			PropertyItem json.RawMessage   `json:"property_item"`
		}
		if json.Unmarshal(raw, &envelope) != nil {
			return prop.Value, "incomplete"
		}
		if envelope.Object == "property_item" && len(response.data) == 1 {
			var item property
			if json.Unmarshal(raw, &item) == nil && item.Kind == prop.Kind && canonicalPropertyID(item.ID) == key.property && len(item.Value) > 0 {
				return item.Value, "captured"
			}
			return prop.Value, "incomplete"
		}
		last := i == len(response.data)-1
		if envelope.Object != "list" || envelope.Results == nil || envelope.HasMore == nil || *envelope.HasMore == last {
			return prop.Value, "incomplete"
		}
		if prop.Kind == "rollup" {
			var item property
			var rollup struct {
				Kind     string          `json:"type"`
				Function string          `json:"function"`
				Number   json.RawMessage `json:"number"`
				Date     json.RawMessage `json:"date"`
			}
			if json.Unmarshal(envelope.PropertyItem, &item) != nil || item.Kind != "rollup" ||
				canonicalPropertyID(item.ID) != key.property || json.Unmarshal(item.Value, &rollup) != nil {
				return prop.Value, "incomplete"
			}
			if rollup.Function == "show_original" {
				// Notion flattens these values into the paginated results,
				// leaving the array in the rollup metadata empty.
				for _, rawItem := range envelope.Results {
					var entry property
					if json.Unmarshal(rawItem, &entry) != nil || entry.Kind == "" || len(entry.Value) == 0 {
						return prop.Value, "incomplete"
					}
					values = append(values, jsonValue(map[string]any{"type": entry.Kind, entry.Kind: entry.Value}))
				}
				if last && rollup.Kind == "array" {
					return jsonValue(map[string]any{"type": "array", "function": rollup.Function, "array": values}), "captured"
				}
			}
			if !last {
				continue
			}
			if (rollup.Kind == "number" && len(rollup.Number) != 0) || (rollup.Kind == "date" && len(rollup.Date) != 0) {
				return item.Value, "captured"
			}
			return prop.Value, "incomplete"
		}
		if prop.Kind == "formula" {
			return prop.Value, "incomplete"
		}
		for _, rawItem := range envelope.Results {
			var item property
			if json.Unmarshal(rawItem, &item) != nil || item.Kind != prop.Kind || canonicalPropertyID(item.ID) != key.property || len(item.Value) == 0 {
				return prop.Value, "incomplete"
			}
			values = append(values, item.Value)
		}
	}
	return jsonValue(values), "captured"
}

func projectCells(ctx context.Context, seed *engine.NotionSeed, pages map[string]sourceObject, fields map[string][]projectedField, pageSources map[string]string, data *capturedData) error {
	for _, pageID := range sortedKeys(pageSources) {
		if err := ctx.Err(); err != nil {
			return err
		}
		source := pageSources[pageID]
		properties := map[string]property{}
		for _, prop := range pages[pageID].Properties {
			id := canonicalPropertyID(prop.ID)
			if _, ok := properties[id]; ok {
				return fmt.Errorf("页面 %s 含重复属性 ID %s", pageID, id)
			}
			properties[id] = prop
		}
		for _, field := range fields[source] {
			prop, ok := properties[canonicalPropertyID(field.prop.ID)]
			cell := engine.ImportedCell{FieldID: field.field.ID, RecordID: pageID, Status: "missing", Display: json.RawMessage("null")}
			if ok && prop.Kind == field.prop.Kind {
				cell.Source, cell.Status = data.propertyValue(pageID, prop)
				cell.Display = displayProperty(prop.Kind, cell.Source)
			}
			if cell.Status != "captured" {
				cell.Message = "来源属性缺失或读取未完成"
			}
			if prop.Kind == "relation" && field.field.Kind == "relation" {
				projectRelation(seed, &cell, field.field, pageSources)
			}
			if cell.Message != "" {
				data.addIssue(pageID, fmt.Sprintf("属性 %s (%s): %s", field.field.Name, field.prop.ID, cell.Message))
			}
			seed.Cells = append(seed.Cells, cell)
		}
	}
	return nil
}

func projectRelation(seed *engine.NotionSeed, cell *engine.ImportedCell, field engine.Field, pageSources map[string]string) {
	var refs []struct{ ID string }
	if len(cell.Source) == 0 || json.Unmarshal(cell.Source, &refs) != nil {
		return
	}
	targets, unresolved := []string{}, []string{}
	seen := make(map[string]bool)
	for _, ref := range refs {
		id, err := normalizedID(ref.ID)
		if err != nil || pageSources[id] != field.Config.TargetCollectionID || seen[id] {
			unresolved = append(unresolved, ref.ID)
			continue
		}
		seen[id] = true
		targets = append(targets, id)
		seed.Edges = append(seed.Edges, engine.Edge{FieldID: field.ID, SourceID: cell.RecordID, TargetID: id})
	}
	cell.Display = jsonValue(targets)
	if len(unresolved) > 0 {
		cell.Status = "unresolved"
		message := "未解析关联目标 " + strings.Join(unresolved, "、")
		if cell.Message != "" {
			message = cell.Message + "。 " + message
		}
		cell.Message = message
	}
}

// A display value provides a simple browser projection. The typed source
// value is stored separately and never reconstructed from this label.
func displayProperty(kind string, raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage("null")
	}
	switch kind {
	case "number":
		var number json.Number
		if json.Unmarshal(raw, &number) == nil {
			f, err := number.Float64()
			original, originalOK := new(big.Rat).SetString(number.String())
			roundTrip, roundTripOK := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))
			if err != nil || !originalOK || !roundTripOK || original.Cmp(roundTrip) != 0 ||
				(f > 9007199254740991 || f < -9007199254740991) {
				return jsonValue(number.String())
			}
		}
	case "title", "rich_text":
		var spans []richSpan
		if json.Unmarshal(raw, &spans) == nil {
			return jsonValue(plainText(spans))
		}
	case "select", "status", "created_by", "last_edited_by":
		var item struct{ ID, Name string }
		if json.Unmarshal(raw, &item) == nil && (item.ID != "" || item.Name != "") {
			return jsonValue(displayTitle(item.Name, item.ID))
		}
	case "multi_select", "people":
		var items []struct{ ID, Name string }
		if json.Unmarshal(raw, &items) == nil {
			labels := make([]string, 0, len(items))
			for _, item := range items {
				labels = append(labels, displayTitle(item.Name, item.ID))
			}
			return jsonValue(labels)
		}
	case "date":
		var value struct {
			Start    string `json:"start"`
			End      string `json:"end"`
			Timezone string `json:"time_zone"`
		}
		if json.Unmarshal(raw, &value) == nil && value.Start != "" {
			label := value.Start
			if value.End != "" {
				label += " → " + value.End
			}
			if value.Timezone != "" {
				label += " (" + value.Timezone + ")"
			}
			return jsonValue(label)
		}
	case "formula", "rollup":
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			var result string
			if json.Unmarshal(fields["type"], &result) == nil && len(fields[result]) != 0 {
				return displayProperty(result, fields[result])
			}
		}
	}
	return raw
}

func jsonValue(value any) json.RawMessage {
	// All callers pass API JSON or concrete string, boolean and slice values.
	body, _ := json.Marshal(value)
	return body
}
