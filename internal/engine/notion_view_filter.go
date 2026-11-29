package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

type viewFilter func(viewRecord) (match, known bool)
type viewCondition func(json.RawMessage) (match, known bool)

func combineViewFilters(filters []viewFilter, any bool) viewFilter {
	return func(record viewRecord) (bool, bool) {
		known := true
		for _, filter := range filters {
			match, ok := filter(record)
			if ok && match == any {
				return any, true
			}
			known = known && ok
		}
		return !any, known
	}
}

func compileViewFilter(raw json.RawMessage, fields map[string]viewField, depth int) (viewFilter, error) {
	if depth > 8 {
		return nil, fmt.Errorf("筛选组合的嵌套超出支持范围")
	}
	if nullJSON(raw) {
		return combineViewFilters(nil, false), nil
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("筛选配置无法读取")
	}
	for _, op := range []string{"and", "or"} {
		if nested, ok := data[op]; ok {
			var entries []json.RawMessage
			if len(data) != 1 || json.Unmarshal(nested, &entries) != nil || len(entries) == 0 {
				return nil, fmt.Errorf("组合筛选 %s 的结构尚未支持", op)
			}
			filters := make([]viewFilter, 0, len(entries))
			for _, entry := range entries {
				filter, err := compileViewFilter(entry, fields, depth+1)
				if err != nil {
					return nil, err
				}
				filters = append(filters, filter)
			}
			return combineViewFilters(filters, op == "or"), nil
		}
	}
	var name string
	if len(data) != 2 || json.Unmarshal(data["property"], &name) != nil || name == "" {
		return nil, fmt.Errorf("此视图的时间戳或其他无字段筛选尚未支持")
	}
	field, ok := resolveViewField(fields, name)
	if !ok {
		return nil, fmt.Errorf("筛选字段 %s 未取得", name)
	}
	delete(data, "property")
	for kind, operations := range data {
		if kind != field.kind && !(field.kind == "title" && kind == "rich_text") {
			return nil, fmt.Errorf("筛选字段 %s 的类型无法对应", name)
		}
		condition, err := compileViewCondition(field, operations, depth)
		if err != nil {
			return nil, fmt.Errorf("字段 %s 的%s", name, err)
		}
		return func(record viewRecord) (bool, bool) {
			cell := record.cells[field.id]
			if !cell.known {
				return false, false
			}
			return condition(cell.raw)
		}, nil
	}
	return nil, fmt.Errorf("筛选缺少匹配条件")
}

func compileViewCondition(field viewField, raw json.RawMessage, depth int) (viewCondition, error) {
	var data map[string]json.RawMessage
	if depth > 8 || json.Unmarshal(raw, &data) != nil || len(data) != 1 {
		return nil, fmt.Errorf("筛选条件结构尚未支持")
	}
	var op string
	var expected json.RawMessage
	for op, expected = range data {
	}
	switch field.kind {
	case "formula", "rollup":
		return compileComputedCondition(field.kind, op, expected, depth+1)
	case "select", "status":
		if op == "equals" || op == "does_not_equal" || op == "group_equals" || op == "group_does_not_equal" {
			return compileOptionCondition(field, op, expected)
		}
	case "relation":
		var id string
		if (op == "contains" || op == "does_not_contain") && json.Unmarshal(expected, &id) == nil && viewUUID(id) != "" {
			return func(raw json.RawMessage) (bool, bool) {
				var refs []viewOption
				if json.Unmarshal(raw, &refs) != nil {
					return false, false
				}
				match := slices.ContainsFunc(refs, func(ref viewOption) bool { return viewUUID(ref.ID) == viewUUID(id) })
				return match == (op == "contains"), true
			}, nil
		}
	case "checkbox":
		var wanted bool
		if (op == "equals" || op == "does_not_equal") && !nullJSON(expected) && json.Unmarshal(expected, &wanted) == nil {
			return func(raw json.RawMessage) (bool, bool) {
				var value bool
				if nullJSON(raw) || json.Unmarshal(raw, &value) != nil {
					return false, false
				}
				return (value == wanted) == (op == "equals"), true
			}, nil
		}
	case "date":
		if condition := compileDateCondition(op, expected); condition != nil {
			return condition, nil
		}
	case "title", "rich_text", "string":
		if condition := compileTextCondition(field.kind, op, expected); condition != nil {
			return condition, nil
		}
	}
	if (op == "is_empty" || op == "is_not_empty") && string(expected) == "true" {
		return func(raw json.RawMessage) (bool, bool) {
			empty := nullJSON(raw) || string(raw) == "[]" || string(raw) == "\"\""
			return empty == (op == "is_empty"), true
		}, nil
	}
	return nil, fmt.Errorf("筛选条件 %s/%s 尚未支持", field.kind, op)
}

type viewOption struct{ ID, Name string }

func compileOptionCondition(field viewField, op string, expected json.RawMessage) (viewCondition, error) {
	var names []string
	if json.Unmarshal(expected, &names) != nil {
		var name string
		if json.Unmarshal(expected, &name) == nil && name != "" {
			names = []string{name}
		}
	}
	if len(names) == 0 || strings.HasPrefix(op, "group_") && field.kind != "status" {
		return nil, fmt.Errorf("筛选选项无法读取")
	}
	negative := op == "does_not_equal" || op == "group_does_not_equal"
	return func(raw json.RawMessage) (bool, bool) {
		var choice viewOption
		if json.Unmarshal(raw, &choice) != nil {
			return false, false
		}
		match := false
		for _, name := range names {
			if strings.HasPrefix(op, "group_") {
				match = slices.Contains(field.groups[name], choice.ID)
			} else if _, ok := field.options["name:"+name]; ok || field.groups[name] == nil {
				match = choice.Name == name
			} else {
				match = slices.Contains(field.groups[name], choice.ID)
			}
			if match {
				break
			}
		}
		return match != negative, true
	}, nil
}

func compileComputedCondition(kind, op string, expected json.RawMessage, depth int) (viewCondition, error) {
	switch op {
	case "any", "none", "every":
		var fields map[string]json.RawMessage
		if kind != "rollup" || json.Unmarshal(expected, &fields) != nil || len(fields) != 1 {
			break
		}
		for field, raw := range fields {
			condition, err := compileViewCondition(viewField{kind: field}, raw, depth)
			if err != nil {
				return nil, err
			}
			return func(value json.RawMessage) (bool, bool) {
				array, ok := computedViewValue(value, "array")
				var items []json.RawMessage
				if !ok || json.Unmarshal(array, &items) != nil {
					return false, false
				}
				known := true
				for _, item := range items {
					raw, ok := computedViewValue(item, field)
					if !ok {
						known = false
						continue
					}
					match, ok := condition(raw)
					if ok && match == (op != "every") {
						return op == "any", true
					}
					known = known && ok
				}
				return op != "any", known
			}, nil
		}
	case "checkbox", "string", "date", "number":
		condition, err := compileViewCondition(viewField{kind: op}, expected, depth)
		if err != nil {
			return nil, err
		}
		resultKind := op
		if op == "checkbox" {
			resultKind = "boolean"
		}
		return func(value json.RawMessage) (bool, bool) {
			raw, ok := computedViewValue(value, resultKind)
			if !ok {
				return false, false
			}
			return condition(raw)
		}, nil
	}
	return nil, fmt.Errorf("筛选条件 %s/%s 尚未支持", kind, op)
}

func computedViewValue(raw json.RawMessage, kind string) (json.RawMessage, bool) {
	var item map[string]json.RawMessage
	var actual string
	if json.Unmarshal(raw, &item) != nil || json.Unmarshal(item["type"], &actual) != nil || actual != kind {
		return nil, false
	}
	return item[kind], len(item[kind]) > 0
}

func compileDateCondition(op string, expected json.RawMessage) viewCondition {
	switch op {
	case "equals", "on_or_after", "on_or_before", "before", "after":
	default:
		return nil
	}
	var target string
	if json.Unmarshal(expected, &target) != nil {
		return nil
	}
	want, ok := viewDate(target)
	if !ok {
		return nil
	}
	return func(raw json.RawMessage) (bool, bool) {
		if nullJSON(raw) {
			return false, true
		}
		var date struct{ Start, End string }
		if json.Unmarshal(raw, &date) != nil || date.End != "" {
			return false, false
		}
		have, ok := viewDate(date.Start)
		if !ok || (len(date.Start) == 10) != (len(target) == 10) {
			return false, false
		}
		switch op {
		case "equals":
			return have.Equal(want), true
		case "on_or_after":
			return !have.Before(want), true
		case "on_or_before":
			return !have.After(want), true
		case "after":
			return have.After(want), true
		default:
			return have.Before(want), true
		}
	}
}

func viewDate(raw string) (time.Time, bool) {
	if len(raw) == 10 {
		date, err := time.Parse(time.DateOnly, raw)
		return date, err == nil
	}
	date, err := time.Parse(time.RFC3339, raw)
	return date, err == nil
}

func compileTextCondition(kind, op string, expected json.RawMessage) viewCondition {
	switch op {
	case "contains", "does_not_contain", "equals", "does_not_equal", "starts_with", "ends_with":
	default:
		return nil
	}
	var target string
	if nullJSON(expected) || json.Unmarshal(expected, &target) != nil {
		return nil
	}
	target = strings.ToLower(target)
	return func(raw json.RawMessage) (bool, bool) {
		value, ok := viewText(kind, raw)
		if !ok {
			return false, false
		}
		value = strings.ToLower(value)
		switch op {
		case "equals", "does_not_equal":
			return (value == target) == (op == "equals"), true
		case "contains", "does_not_contain":
			return strings.Contains(value, target) == (op == "contains"), true
		case "starts_with":
			return strings.HasPrefix(value, target), true
		default:
			return strings.HasSuffix(value, target), true
		}
	}
}

func viewText(kind string, raw json.RawMessage) (string, bool) {
	if kind == "string" {
		var value string
		err := json.Unmarshal(raw, &value)
		return value, err == nil
	}
	var spans []struct {
		Text string `json:"plain_text"`
	}
	if json.Unmarshal(raw, &spans) != nil {
		return "", false
	}
	var text strings.Builder
	for _, span := range spans {
		text.WriteString(span.Text)
	}
	return text.String(), true
}

func viewUUID(raw string) string {
	id := strings.ToLower(strings.ReplaceAll(raw, "-", ""))
	if len(id) != 32 {
		return ""
	}
	for _, r := range id {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return ""
		}
	}
	return id
}
