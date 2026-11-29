package engine

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

func viewOptionOrder(raw, kind string) (map[string]int, map[string][]string) {
	var schema map[string]json.RawMessage
	var config struct {
		Options []viewOption
		Groups  []struct {
			Name string
			IDs  []string `json:"option_ids"`
		}
	}
	if json.Unmarshal([]byte(raw), &schema) != nil || json.Unmarshal(schema[kind], &config) != nil {
		return nil, nil
	}
	groups := map[string][]string{}
	options := map[string]int{}
	for _, group := range config.Groups {
		groups[group.Name] = group.IDs
		for _, id := range group.IDs {
			if _, ok := options["id:"+id]; !ok {
				options["id:"+id] = len(options)
			}
		}
	}
	for _, option := range config.Options {
		key := "id:" + option.ID
		rank, ok := options[key]
		if !ok {
			rank = len(options)
			options[key] = rank
		}
		options["name:"+option.Name] = rank
	}
	return options, groups
}

type viewSort struct {
	field viewField
	desc  bool
}

type viewSortKey struct {
	kind    string
	number  float64
	text    string
	date    time.Time
	ranks   []int
	unknown bool
}

func viewSorts(view savedViewConfig, fields map[string]viewField) ([]viewSort, error) {
	sorts := make([]viewSort, 0, len(view.Sorts))
	for _, sort := range view.Sorts {
		field, ok := resolveViewField(fields, sort.Property)
		if !ok || sort.Timestamp != "" || sort.Direction != "ascending" && sort.Direction != "descending" {
			return sorts, fmt.Errorf("部分排序字段或方向未取得")
		}
		switch field.kind {
		case "date", "created_time", "last_edited_time", "status", "select", "multi_select", "title", "rich_text", "number", "checkbox", "formula", "rollup":
			sorts = append(sorts, viewSort{field: field, desc: sort.Direction == "descending"})
		default:
			return sorts, fmt.Errorf("排序字段 %s 的类型尚未支持，该排序及之后的规则暂未应用", sort.Property)
		}
	}
	return sorts, nil
}

func orderViewRecords(records []viewRecord, sorts []viewSort) ([]string, bool, bool) {
	type orderedRecord struct {
		id   string
		keys []viewSortKey
	}
	rows := make([]orderedRecord, 0, len(records))
	known := true
	for _, record := range records {
		row := orderedRecord{id: record.id, keys: make([]viewSortKey, 0, len(sorts))}
		for _, sort := range sorts {
			cell := record.cells[sort.field.id]
			key := makeViewSortKey(sort.field, cell)
			row.keys = append(row.keys, key)
			known = known && !key.unknown
		}
		rows = append(rows, row)
	}
	compare := func(left, right orderedRecord) int {
		for i, sort := range sorts {
			a, b := left.keys[i], right.keys[i]
			if a.kind == "" || b.kind == "" {
				if a.kind == b.kind {
					continue
				}
				// Null and unknown values remain last in both directions.
				return cmp.Compare(b.kind, a.kind)
			}
			value := a.compare(b)
			if value != 0 {
				if sort.desc {
					return -value
				}
				return value
			}
		}
		return 0
	}
	slices.SortStableFunc(rows, compare)
	tied := false
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.id
		tied = tied || i > 0 && compare(rows[i-1], row) == 0
	}
	return ids, known, tied
}

func (a viewSortKey) compare(b viewSortKey) int {
	if a.kind != b.kind {
		return cmp.Compare(a.kind, b.kind)
	}
	switch a.kind {
	case "number":
		return cmp.Compare(a.number, b.number)
	case "text":
		return strings.Compare(a.text, b.text)
	case "date":
		return a.date.Compare(b.date)
	case "ranks":
		return slices.Compare(a.ranks, b.ranks)
	}
	return 0
}

func makeViewSortKey(field viewField, cell viewCell) viewSortKey {
	if !cell.known {
		return viewSortKey{unknown: true}
	}
	raw := cell.raw
	if nullJSON(raw) {
		return viewSortKey{}
	}
	key := viewSortKey{}
	var err error
	switch field.kind {
	case "formula", "rollup":
		var result struct{ Type string }
		if json.Unmarshal(raw, &result) == nil {
			if value, ok := computedViewValue(raw, result.Type); ok && result.Type != "formula" && result.Type != "rollup" {
				return makeViewSortKey(viewField{kind: result.Type}, viewCell{known: true, raw: value})
			}
		}
	case "title", "rich_text", "string":
		if text, ok := viewText(field.kind, raw); ok {
			return viewSortKey{kind: "text", text: strings.ToLower(text)}
		}
	case "select", "status", "multi_select":
		var options []viewOption
		if field.kind == "multi_select" {
			err = json.Unmarshal(raw, &options)
		} else {
			options = make([]viewOption, 1)
			err = json.Unmarshal(raw, &options[0])
		}
		if err == nil {
			key.kind = "ranks"
			for _, option := range options {
				rank, ok := field.options["id:"+option.ID]
				if !ok {
					return viewSortKey{unknown: true}
				}
				key.ranks = append(key.ranks, rank)
			}
			if len(key.ranks) == 0 {
				return viewSortKey{}
			}
			slices.Sort(key.ranks)
			return key
		}
	case "date", "created_time", "last_edited_time":
		var date struct{ Start string }
		if field.kind == "date" {
			err = json.Unmarshal(raw, &date)
		} else {
			err = json.Unmarshal(raw, &date.Start)
		}
		if parsed, ok := viewDate(date.Start); err == nil && ok {
			return viewSortKey{kind: "date", date: parsed}
		}
	case "checkbox", "boolean":
		var checked bool
		if json.Unmarshal(raw, &checked) == nil {
			key.kind = "number"
			if checked {
				key.number = 1
			}
			return key
		}
	case "number":
		if json.Unmarshal(raw, &key.number) == nil && math.Abs(key.number) < 9007199254740992 {
			key.kind = "number"
			return key
		}
	}
	return viewSortKey{unknown: true}
}
