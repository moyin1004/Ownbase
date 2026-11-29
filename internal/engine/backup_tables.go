package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

type backupTable struct {
	name     string
	columns  []string
	order    string
	optional bool // A workspace created before the Notion importer may lack these tables.
}

var backupTables = []backupTable{
	{"collections", []string{"id", "name"}, "rowid", false},
	{"fields", []string{"id", "collection_id", "name", "kind", "config"}, "rowid", false},
	{"records", []string{"id", "collection_id", "title", "note_id"}, "rowid", false},
	{"field_values", []string{"record_id", "field_id", "collection_id", "value_json"}, "record_id,field_id", false},
	{"relation_edges", []string{"field_id", "source_id", "target_id", "position"}, "rowid", false},
	{"notion_objects", []string{"kind", "id", "source_json"}, "kind,id", true},
	{"notion_cells", []string{"record_id", "field_id", "status", "message", "source_json", "display_json"}, "record_id,field_id", true},
}

func (t backupTable) path() string { return "database/" + t.name + ".json" }

func writeTable(ctx context.Context, tx *sql.Tx, out io.Writer, table backupTable) error {
	if table.optional {
		var found int
		err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name=?", table.name).Scan(&found)
		if err != nil {
			return err
		}
		if found == 0 {
			_, err = io.WriteString(out, "[]\n")
			return err
		}
	}
	query := "SELECT " + strings.Join(table.columns, ",") + " FROM " + table.name + " ORDER BY " + table.order
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()

	if _, err = io.WriteString(out, "[\n"); err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	first := true
	for rows.Next() {
		values := make([]any, len(table.columns))
		targets := make([]any, len(values))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			return err
		}
		record := make(map[string]any, len(values))
		for i, column := range table.columns {
			switch value := values[i].(type) {
			case nil, string, int64:
				record[column] = value
			default:
				return fmt.Errorf("表 %s 的字段 %s 出现未预期的存储类型", table.name, column)
			}
		}
		if !first {
			if _, err := io.WriteString(out, ",\n"); err != nil {
				return err
			}
		}
		first = false
		if err := encoder.Encode(record); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = io.WriteString(out, "]\n")
	return err
}

func readTable(ctx context.Context, tx *sql.Tx, input io.Reader, table backupTable) error {
	decoder := json.NewDecoder(input)
	decoder.UseNumber()
	start, err := decoder.Token()
	if err != nil || start != json.Delim('[') {
		return fmt.Errorf("%s 需要 JSON 数组", table.path())
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(table.columns)), ",")
	statement, err := tx.PrepareContext(ctx, "INSERT INTO "+table.name+"("+strings.Join(table.columns, ",")+") VALUES("+placeholders+")")
	if err != nil {
		return err
	}
	defer statement.Close()
	for row := 1; decoder.More(); row++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		values, err := readTableRow(decoder, table)
		if err == nil {
			_, err = statement.ExecContext(ctx, values...)
		}
		if err != nil {
			return fmt.Errorf("%s 第 %d 行: %w", table.path(), row, err)
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim(']') {
		return fmt.Errorf("%s 缺少数组结尾", table.path())
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("%s 数组后有多余数据", table.path())
	}
	return nil
}

func readTableRow(decoder *json.Decoder, table backupTable) ([]any, error) {
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("表记录需要 JSON 对象")
	}
	values := make([]any, len(table.columns))
	seen := make([]bool, len(values))
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := key.(string)
		index := slices.Index(table.columns, name)
		if !ok || index < 0 || seen[index] {
			return nil, fmt.Errorf("未知或重复的字段 %v", key)
		}
		seen[index] = true
		value, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		switch {
		case name == "position":
			number, ok := value.(json.Number)
			if !ok {
				return nil, errors.New("关联顺序需要整数")
			}
			position, err := number.Int64()
			if err != nil || position < 0 {
				return nil, errors.New("关联顺序需要非负整数")
			}
			values[index] = position
		case value == nil && (name == "note_id" || name == "source_json" || name == "display_json"):
		default:
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("字段 %s 需要字符串", name)
			}
			values[index] = text
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || slices.Contains(seen, false) {
		return nil, errors.New("表记录缺少字段或对象结尾")
	}
	return values, nil
}
