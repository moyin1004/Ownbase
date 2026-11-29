package notion

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"ownbase/internal/engine"
)

type sourceObject struct {
	ID         string              `json:"id"`
	Object     string              `json:"object"`
	URL        string              `json:"url"`
	Type       string              `json:"type"`
	Title      []richSpan          `json:"title"`
	Properties map[string]property `json:"properties"`
	Parent     struct {
		DataSourceID string `json:"data_source_id"`
		DatabaseID   string `json:"database_id"`
	} `json:"parent"`
	DataSources []struct{ ID string } `json:"data_sources"`
}

type property struct {
	ID    string
	Kind  string
	Value json.RawMessage
	Raw   json.RawMessage
}

func (p *property) UnmarshalJSON(raw []byte) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return err
	}
	if err := json.Unmarshal(keys["id"], &p.ID); err != nil {
		return err
	}
	if err := json.Unmarshal(keys["type"], &p.Kind); err != nil {
		return err
	}
	p.Value = keys[p.Kind]
	p.Raw = slices.Clone(raw)
	return nil
}

type projectedField struct {
	field engine.Field
	prop  property
}

func stableID(parts ...string) string {
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return fmt.Sprintf("%x", digest[:16])
}

func projectCapture(ctx context.Context, data *capturedData) (engine.NotionSeed, error) {
	var seed engine.NotionSeed
	objects := map[string]map[string]sourceObject{
		"page": {}, "data_source": {}, "database": {}, "view": {},
	}
	rowSources := map[string]string{}
	rowSnapshots := map[string]json.RawMessage{}
	templates := map[string]json.RawMessage{}
	for _, key := range data.sortedTasks() {
		if err := ctx.Err(); err != nil {
			return seed, err
		}
		response := data.responses[key]
		if target := objects[key.kind]; target != nil && response.read.Complete {
			if len(response.data) != 1 {
				return seed, fmt.Errorf("已完成的 %s 读取应包含一个响应 %s", key.kind, key.id)
			}
			object, err := decodeSourceObject(response.data[0], key)
			if err != nil {
				return seed, err
			}
			target[key.id] = object
			seed.Objects = append(seed.Objects, engine.ImportedObject{Kind: key.kind, ID: key.id, JSON: response.data[0]})
		}
		if key.kind == "rows" || key.kind == "archived_rows" {
			if err := collectRows(data, rowSources, rowSnapshots, key.id, response); err != nil {
				return seed, err
			}
		}
		if key.kind == "templates" {
			if err := collectTemplates(templates, response); err != nil {
				return seed, err
			}
		}
	}
	for _, id := range sortedKeys(rowSnapshots) {
		if existing := objects["page"][id]; existing.ID != "" {
			continue
		}
		raw := rowSnapshots[id]
		page, err := decodeSourceObject(raw, captureTask{kind: "page", id: id})
		if err != nil {
			return seed, err
		}
		if page.Properties != nil {
			objects["page"][id] = page
			seed.Objects = append(seed.Objects, engine.ImportedObject{Kind: "page", ID: id, JSON: raw})
			data.addIssue(id, "页面详情未取得，记录保留数据源查询快照")
		}
	}
	for _, id := range sortedKeys(templates) {
		seed.Objects = append(seed.Objects, engine.ImportedObject{Kind: "template", ID: id, JSON: templates[id]})
	}
	// View configuration and database containers stay queryable in SQLite,
	// while the editable local collections represent individual data sources.
	fields := projectFields(&seed, objects["data_source"], objects["database"], data)
	pageSources := projectRecords(&seed, objects["page"], fields, rowSources, templates, data)
	if err := projectCells(ctx, &seed, objects["page"], fields, pageSources, data); err != nil {
		return seed, err
	}
	return seed, nil
}

func (c *capturedData) sortedTasks() []captureTask {
	tasks := make([]captureTask, 0, len(c.responses))
	for key := range c.responses {
		tasks = append(tasks, key)
	}
	slices.SortFunc(tasks, func(a, b captureTask) int {
		return strings.Compare(a.kind+"\x00"+a.id+"\x00"+a.property, b.kind+"\x00"+b.id+"\x00"+b.property)
	})
	return tasks
}

func decodeSourceObject(raw json.RawMessage, key captureTask) (sourceObject, error) {
	var object sourceObject
	if err := json.Unmarshal(raw, &object); err != nil {
		return object, err
	}
	id, err := normalizedID(object.ID)
	if err != nil || key.id != id || key.kind != object.Object {
		return object, fmt.Errorf("归档对象与采集清单不匹配 %s %s", key.kind, key.id)
	}
	return object, nil
}

func collectRows(data *capturedData, rowSources map[string]string, snapshots map[string]json.RawMessage, source string, response capturedResponse) error {
	for _, raw := range response.data {
		var page listResponse
		if err := json.Unmarshal(raw, &page); err != nil {
			return err
		}
		for _, item := range page.Results {
			var row struct{ ID, Object string }
			if err := json.Unmarshal(item, &row); err != nil {
				return err
			}
			if row.Object != "page" {
				continue
			}
			id, err := normalizedID(row.ID)
			if err != nil {
				return err
			}
			if previous := rowSources[id]; previous != "" && previous != source {
				data.addIssue(id, "记录出现在多个数据源，本地投影需要核对所属关系")
				continue
			}
			rowSources[id] = source
			snapshots[id] = item
		}
	}
	return nil
}

func collectTemplates(templates map[string]json.RawMessage, response capturedResponse) error {
	for _, raw := range response.data {
		var page listResponse
		if err := json.Unmarshal(raw, &page); err != nil {
			return err
		}
		for _, item := range page.Templates {
			var template struct{ ID string }
			if err := json.Unmarshal(item, &template); err != nil {
				return err
			}
			id, err := normalizedID(template.ID)
			if err != nil {
				// The capture report already records malformed template entries.
				continue
			}
			templates[id] = item
		}
	}
	return nil
}

func projectFields(seed *engine.NotionSeed, sources, databases map[string]sourceObject, data *capturedData) map[string][]projectedField {
	fields := make(map[string][]projectedField)
	for _, id := range sortedKeys(sources) {
		source := sources[id]
		fields[id] = nil
		seed.Collections = append(seed.Collections, engine.Collection{ID: id, Name: displayTitle(plainText(source.Title), "未命名数据源")})
		for _, name := range sortedKeys(source.Properties) {
			prop := source.Properties[name]
			field := engine.Field{
				ID: stableID("notion-field", id, canonicalPropertyID(prop.ID)), CollectionID: id,
				Name: name, Kind: "text", Config: engine.FieldConfig{NotionType: prop.Kind},
			}
			switch prop.Kind {
			case "number", "checkbox":
				field.Kind = prop.Kind
			case "relation":
				if target := relationTarget(prop.Value, databases); sources[target].ID != "" {
					field.Kind = "relation"
					field.Config.TargetCollectionID = target
					field.Config.Multiple = true
				} else {
					data.addIssue(field.ID, "关联数据源未取得，保留来源目标")
				}
			case "formula", "rollup":
				data.addIssue(field.ID, "保留 Notion 计算定义和来源结果，当前以快照显示")
			}
			fields[id] = append(fields[id], projectedField{field: field, prop: prop})
			seed.Fields = append(seed.Fields, field)
			seed.Objects = append(seed.Objects, engine.ImportedObject{Kind: "field", ID: field.ID, JSON: prop.Raw})
		}
	}
	return fields
}

func projectRecords(seed *engine.NotionSeed, pages map[string]sourceObject, fields map[string][]projectedField, rowSources map[string]string, templates map[string]json.RawMessage, data *capturedData) map[string]string {
	pageSources := map[string]string{}
	for _, id := range sortedKeys(pages) {
		page := pages[id]
		title := data.pageTitle(id, page)
		note := data.projectNote(id, title, page.URL, pages)
		seed.Notes = append(seed.Notes, note)
		if _, isTemplate := templates[id]; isTemplate && rowSources[id] == "" {
			continue
		}
		source := ""
		if page.Parent.DataSourceID != "" {
			source, _ = normalizedID(page.Parent.DataSourceID)
		}
		if rowSources[id] != "" && source != "" && rowSources[id] != source {
			data.addIssue(id, "页面所属数据源与记录查询结果不同")
		} else if source == "" {
			source = rowSources[id]
		}
		if source != "" {
			if _, ok := fields[source]; ok {
				pageSources[id] = source
				seed.Records = append(seed.Records, engine.Record{ID: id, CollectionID: source, Title: title, NoteID: id})
			} else {
				data.addIssue(id, "记录的数据源未取得，当前作为独立笔记显示")
			}
		}
	}
	for _, id := range sortedKeys(rowSources) {
		if _, ok := pages[id]; !ok {
			data.addIssue(id, "查询结果包含该记录，但页面详情未取得")
		}
	}
	return pageSources
}

func relationTarget(raw json.RawMessage, databases map[string]sourceObject) string {
	var relation struct {
		Source   string `json:"data_source_id"`
		Database string `json:"database_id"`
	}
	if json.Unmarshal(raw, &relation) != nil {
		return ""
	}
	if id, err := normalizedID(relation.Source); err == nil {
		return id
	}
	id, _ := normalizedID(relation.Database)
	db := databases[id]
	if len(db.DataSources) == 1 {
		target, _ := normalizedID(db.DataSources[0].ID)
		return target
	}
	return ""
}

func canonicalPropertyID(id string) string {
	if decoded, err := url.PathUnescape(id); err == nil {
		return url.PathEscape(decoded)
	}
	return id
}

func displayTitle(title, fallback string) string {
	if strings.TrimSpace(title) == "" {
		return fallback
	}
	// The full title is retained in its structured source property.
	for len(title) > 240 {
		_, size := utf8.DecodeLastRuneInString(title)
		title = title[:len(title)-size]
	}
	return title
}

func (c *capturedData) pageTitle(id string, page sourceObject) string {
	for _, name := range sortedKeys(page.Properties) {
		prop := page.Properties[name]
		if prop.Kind == "title" {
			value, _ := c.propertyValue(id, prop)
			var spans []richSpan
			if json.Unmarshal(value, &spans) == nil {
				return displayTitle(plainText(spans), "无标题")
			}
		}
	}
	return displayTitle(plainText(page.Title), "无标题")
}
