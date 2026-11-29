package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
)

type SavedView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type ViewColumn struct {
	FieldID string `json:"fieldId"`
	Width   int    `json:"width,omitempty"`
}

type ViewPreview struct {
	Records     []string     `json:"records"`
	Columns     []ViewColumn `json:"columns"`
	UsesColumns bool         `json:"usesColumns"`
	UnknownRows int          `json:"unknownRows"`
	Unavailable string       `json:"unavailable,omitempty"`
	Warnings    []string     `json:"warnings"`
}

type savedViewConfig struct {
	Kind         string                     `json:"type"`
	Filter       json.RawMessage            `json:"filter"`
	QuickFilters map[string]json.RawMessage `json:"quick_filters"`
	Sorts        []struct {
		Property, Timestamp, Direction string
	} `json:"sorts"`
	Config struct {
		Properties []struct {
			ID      string `json:"property_id"`
			Name    string `json:"property_name"`
			Visible *bool  `json:"visible"`
			Width   int    `json:"width"`
		} `json:"properties"`
		GroupBy  json.RawMessage `json:"group_by"`
		Subtasks json.RawMessage `json:"subtasks"`
	} `json:"configuration"`
}

type viewField struct {
	id, kind string
	options  map[string]int
	groups   map[string][]string
}

type viewCell struct {
	known bool
	raw   json.RawMessage
}

type viewRecord struct {
	id    string
	cells map[string]viewCell
}

const viewsByCollection = `kind='view' AND lower(replace(json_extract(source_json,'$.data_source_id'),'-',''))=?`

func (e *Engine) SavedViews(ctx context.Context, collectionID string) ([]SavedView, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	views := []SavedView{}
	rows, err := e.db.QueryContext(ctx, `SELECT id, coalesce(json_extract(source_json,'$.name'),''), coalesce(json_extract(source_json,'$.type'),'') FROM notion_objects WHERE `+viewsByCollection+` ORDER BY 2,id`, collectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var view SavedView
		if err := rows.Scan(&view.ID, &view.Name, &view.Kind); err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, rows.Err()
}

func (e *Engine) PreviewSavedView(ctx context.Context, collectionID, viewID string) (ViewPreview, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	result := ViewPreview{Records: []string{}, Columns: []ViewColumn{}, Warnings: []string{}}
	var raw string
	err := e.db.QueryRowContext(ctx, `SELECT source_json FROM notion_objects WHERE `+viewsByCollection+` AND id=?`, collectionID, viewID).Scan(&raw)
	if err == sql.ErrNoRows {
		return result, ErrNotFound
	}
	if err != nil {
		return result, err
	}
	var view savedViewConfig
	if err = json.Unmarshal([]byte(raw), &view); err != nil {
		return result, err
	}
	fields, err := e.viewFields(ctx, collectionID)
	if err != nil {
		return result, err
	}
	result.setColumns(view, fields)
	if view.Kind != "table" {
		result.Warnings = append(result.Warnings, "当前使用表格展示此视图，原布局保留在归档中")
	}
	if !nullJSON(view.Config.GroupBy) || !nullJSON(view.Config.Subtasks) {
		result.Warnings = append(result.Warnings, "分组和子项的展示设置尚未复现")
	}
	predicate, err := compileViewFilter(view.Filter, fields, 0)
	if err != nil {
		result.Unavailable = err.Error()
		return result, nil
	}
	for _, name := range slices.Sorted(maps.Keys(view.QuickFilters)) {
		filter := view.QuickFilters[name]
		if string(filter) == "{}" || nullJSON(filter) {
			continue
		}
		var item map[string]json.RawMessage
		if err := json.Unmarshal(filter, &item); err != nil || len(item) != 1 {
			result.Unavailable = "此视图包含尚未支持的快速筛选"
			return result, nil
		}
		item["property"], _ = json.Marshal(name)
		rawQuick, _ := json.Marshal(item)
		quick, err := compileViewFilter(rawQuick, fields, 0)
		if err != nil {
			result.Unavailable = err.Error()
			return result, nil
		}
		predicate = combineViewFilters([]viewFilter{predicate, quick}, false)
	}
	sorts, err := viewSorts(view, fields)
	if err != nil {
		result.Warnings = append(result.Warnings, err.Error())
	}
	records, err := e.viewRecords(ctx, collectionID)
	if err != nil {
		return result, err
	}
	visible := records[:0]
	for _, record := range records {
		match, known := predicate(record)
		if !known {
			result.UnknownRows++
		} else if match {
			visible = append(visible, record)
		}
	}
	rows, sortKnown, tied := orderViewRecords(visible, sorts)
	if !sortKnown {
		result.Warnings = append(result.Warnings, "部分排序值尚未取得或无法比较，查不到排序值的记录靠后显示")
	}
	if tied {
		result.Warnings = append(result.Warnings, "未指定排序或排序值相同的记录按本地顺序显示")
	}
	result.Records = rows
	return result, nil
}

func (v *ViewPreview) setColumns(view savedViewConfig, fields map[string]viewField) {
	v.UsesColumns = view.Config.Properties != nil
	seen := map[string]bool{}
	for _, column := range view.Config.Properties {
		if column.Visible != nil && !*column.Visible {
			continue
		}
		field, ok := resolveViewField(fields, column.ID)
		if !ok && column.ID == "" {
			field, ok = resolveViewField(fields, column.Name)
		}
		if !ok {
			v.Warnings = append(v.Warnings, "部分列配置对应的字段未取得")
			continue
		}
		if !seen[field.id] {
			v.Columns = append(v.Columns, ViewColumn{FieldID: field.id, Width: column.Width})
			seen[field.id] = true
		}
	}
}

func (e *Engine) viewFields(ctx context.Context, id string) (map[string]viewField, error) {
	rows, err := e.db.QueryContext(ctx, `SELECT f.id,f.name,o.source_json FROM fields f JOIN notion_objects o ON o.kind='field' AND o.id=f.id WHERE f.collection_id=? ORDER BY f.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	fields := map[string]viewField{}
	for rows.Next() {
		var field viewField
		var name, raw string
		if err := rows.Scan(&field.id, &name, &raw); err != nil {
			return nil, err
		}
		var source struct{ ID, Type string }
		if err := json.Unmarshal([]byte(raw), &source); err != nil {
			return nil, err
		}
		field.kind = source.Type
		field.options, field.groups = viewOptionOrder(raw, field.kind)
		if source.ID != "" {
			key, err := url.PathUnescape(source.ID)
			if err == nil {
				fields["id:"+key] = field
			}
		}
		fields["name:"+name] = field
	}
	return fields, rows.Err()
}

func resolveViewField(fields map[string]viewField, reference string) (viewField, bool) {
	if label, err := url.PathUnescape(reference); err == nil {
		if field, ok := fields["id:"+label]; ok {
			return field, true
		}
	}
	field, ok := fields["name:"+reference]
	return field, ok
}

func (e *Engine) viewRecords(ctx context.Context, collectionID string) ([]viewRecord, error) {
	rows, err := e.db.QueryContext(ctx, `SELECT r.id, c.field_id, c.status, c.source_json
		FROM records r JOIN notion_objects p ON p.kind='page' AND p.id=r.id
		LEFT JOIN notion_cells c ON c.record_id=r.id
		WHERE r.collection_id=? AND coalesce(json_extract(p.source_json,'$.in_trash'),0)=0
		AND coalesce(json_extract(p.source_json,'$.is_archived'),json_extract(p.source_json,'$.archived'),0)=0
		ORDER BY r.id,c.field_id`, collectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []viewRecord
	for rows.Next() {
		var id string
		var field, status, raw sql.NullString
		if err := rows.Scan(&id, &field, &status, &raw); err != nil {
			return nil, err
		}
		if len(records) == 0 || records[len(records)-1].id != id {
			records = append(records, viewRecord{id: id, cells: map[string]viewCell{}})
		}
		if field.Valid {
			records[len(records)-1].cells[field.String] = viewCell{
				known: status.String == "captured" && raw.Valid,
				raw:   json.RawMessage(raw.String),
			}
		}
	}
	return records, rows.Err()
}

func nullJSON(raw json.RawMessage) bool {
	return len(raw) == 0 || strings.TrimSpace(string(raw)) == "null"
}
