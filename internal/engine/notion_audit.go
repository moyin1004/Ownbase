package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"slices"
	"strings"
)

// ProjectionDifference points to a discrepancy without copying note content
// or property values into the audit report.
type ProjectionDifference struct {
	Kind   string   `json:"kind"`
	IDs    []string `json:"ids"`
	Status string   `json:"status"`
	Fields []string `json:"fields,omitempty"`
}

type ProjectionAudit struct {
	Checked     map[string]int         `json:"checked"`
	Differences []ProjectionDifference `json:"differences"`
}

// AuditNotion compares the supplied projection and evidence files with the
// persisted workspace. It does not run import, rebuild indexes, or save notes.
func AuditNotion(ctx context.Context, workspace string, expected NotionSeed, files []BackupEntry) (ProjectionAudit, error) {
	result := ProjectionAudit{Checked: map[string]int{}, Differences: []ProjectionDifference{}}
	ws, err := openReadWorkspace(ctx, workspace)
	if err != nil {
		return result, err
	}
	defer ws.close()
	if _, err := backupSchemaVersion(ctx, ws.tx); err != nil {
		return result, err
	}
	for _, table := range notionAuditTables(expected) {
		if err := compareNotionTable(ctx, ws.tx, table, &result); err != nil {
			return result, err
		}
	}
	for _, note := range expected.Notes {
		normalized, err := normalizeNotionNote(note)
		if err != nil {
			return result, err
		}
		md, err := encodeNote(normalized)
		if err != nil {
			return result, err
		}
		filename := "notes/" + note.ID + ".md"
		files = append(files, BackupEntry{Path: filename, SHA256: digest(md), Bytes: int64(len(md))})
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		kind := "source_file"
		switch {
		case strings.HasPrefix(file.Path, "notes/"):
			kind = "note"
		case strings.HasPrefix(file.Path, "assets/"):
			kind = "attachment"
		}
		result.Checked[kind]++
		status, err := compareAuditFile(ctx, ws.root, file)
		if err != nil {
			return result, err
		}
		if status != "" {
			result.Differences = append(result.Differences, ProjectionDifference{Kind: kind, IDs: []string{file.Path}, Status: status})
		}
	}
	return result, nil
}

type tableCheck struct {
	name       string
	columns    string
	keySize    int
	want       [][]any
	unexpected func([]any) bool
}

func notionAuditTables(seed NotionSeed) []tableCheck {
	tables := []tableCheck{
		{name: "collection", columns: "id,name", keySize: 1},
		{name: "field", columns: "id,collection_id,name,kind,config", keySize: 1},
		{name: "record", columns: "id,collection_id,title,note_id", keySize: 1},
		{name: "relation", columns: "field_id,source_id,target_id,position", keySize: 3},
		{name: "source_object", columns: "kind,id,source_json", keySize: 2},
		{name: "source_cell", columns: "record_id,field_id,status,message,source_json,display_json", keySize: 2},
	}
	for _, collection := range seed.Collections {
		tables[0].want = append(tables[0].want, []any{collection.ID, collection.Name})
	}
	fields := make(map[string]bool, len(seed.Fields))
	for _, field := range seed.Fields {
		fields[field.ID] = true
		config, _ := json.Marshal(field.Config)
		tables[1].want = append(tables[1].want, []any{field.ID, field.CollectionID, field.Name, field.Kind, string(config)})
	}
	records := make(map[string]bool, len(seed.Records))
	for _, record := range seed.Records {
		records[record.ID] = true
		tables[2].want = append(tables[2].want, []any{record.ID, record.CollectionID, record.Title, nullableText(record.NoteID)})
	}
	positions := map[[2]string]int64{}
	for _, edge := range seed.Edges {
		key := [2]string{edge.FieldID, edge.SourceID}
		tables[3].want = append(tables[3].want, []any{edge.FieldID, edge.SourceID, edge.TargetID, positions[key]})
		positions[key]++
	}
	tables[3].unexpected = func(row []any) bool {
		return fields[row[0].(string)] && records[row[1].(string)]
	}
	for _, object := range seed.Objects {
		tables[4].want = append(tables[4].want, []any{object.Kind, object.ID, string(object.JSON)})
	}
	for _, cell := range seed.Cells {
		tables[5].want = append(tables[5].want, []any{
			cell.RecordID, cell.FieldID, cell.Status, cell.Message, nullableText(string(cell.Source)), nullableText(string(cell.Display)),
		})
	}
	tables[4].unexpected = func(row []any) bool { return true }
	tables[5].unexpected = func(row []any) bool { return true }
	return tables
}

func nullableText(value string) any {
	if value == "" {
		return nil
	}
	return value
}

var projectionTables = map[string]string{
	"collection": "collections", "field": "fields", "record": "records",
	"relation": "relation_edges", "source_object": "notion_objects", "source_cell": "notion_cells",
}

func compareNotionTable(ctx context.Context, tx *sql.Tx, table tableCheck, result *ProjectionAudit) error {
	columns := strings.Split(table.columns, ",")
	want := make(map[string][]any, len(table.want))
	for _, row := range table.want {
		id := rowID(row, table.keySize)
		if _, duplicated := want[id]; duplicated {
			return fmt.Errorf("采集投影包含重复对象 %s %v", table.name, rowIDs(row, table.keySize))
		}
		want[id] = row
	}
	result.Checked[table.name] = len(want)
	rows, err := tx.QueryContext(ctx, "SELECT "+table.columns+" FROM "+projectionTables[table.name])
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		row := make([]any, len(columns))
		destinations := make([]any, len(row))
		for i := range row {
			destinations[i] = &row[i]
		}
		if err := rows.Scan(destinations...); err != nil {
			return err
		}
		id := rowID(row, table.keySize)
		expected, ok := want[id]
		if !ok {
			if table.unexpected != nil && table.unexpected(row) {
				result.Differences = append(result.Differences, ProjectionDifference{
					Kind: table.name, IDs: rowIDs(row, table.keySize), Status: "unexpected",
				})
			}
			continue
		}
		delete(want, id)
		changed := []string{}
		for i := table.keySize; i < len(row); i++ {
			if !auditColumnEqual(columns[i], row[i], expected[i]) {
				changed = append(changed, columns[i])
			}
		}
		if len(changed) != 0 {
			result.Differences = append(result.Differences, ProjectionDifference{
				Kind: table.name, IDs: rowIDs(row, table.keySize), Status: "changed", Fields: changed,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	missing := make([]string, 0, len(want))
	for id := range want {
		missing = append(missing, id)
	}
	slices.Sort(missing)
	for _, id := range missing {
		result.Differences = append(result.Differences, ProjectionDifference{
			Kind: table.name, IDs: rowIDs(want[id], table.keySize), Status: "missing",
		})
	}
	return nil
}

func rowID(row []any, size int) string {
	return strings.Join(rowIDs(row, size), "\x00")
}

func rowIDs(row []any, size int) []string {
	ids := make([]string, size)
	for i := range ids {
		ids[i] = row[i].(string)
	}
	return ids
}

func auditColumnEqual(column string, left, right any) bool {
	if left == right {
		return true
	}
	if column != "config" && !strings.HasSuffix(column, "_json") {
		return false
	}
	l, leftText := left.(string)
	r, rightText := right.(string)
	if !leftText || !rightText {
		return false
	}
	var a, b any
	for _, item := range []struct {
		raw  string
		into *any
	}{{l, &a}, {r, &b}} {
		decoder := json.NewDecoder(strings.NewReader(item.raw))
		decoder.UseNumber()
		if err := decoder.Decode(item.into); err != nil {
			return false
		}
	}
	return reflect.DeepEqual(a, b)
}

func compareAuditFile(ctx context.Context, root *os.Root, entry BackupEntry) (string, error) {
	if !fs.ValidPath(entry.Path) || entry.Path == "." || entry.Bytes < 0 {
		return "", fmt.Errorf("核对清单路径无效 %q", entry.Path)
	}
	info, err := root.Lstat(entry.Path)
	if errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() != entry.Bytes {
		return "changed", nil
	}
	file, err := root.Open(entry.Path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(contextReader{ctx, file}, entry.Bytes+1))
	if err != nil {
		return "", err
	}
	if n != entry.Bytes || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
		return "changed", nil
	}
	return "", nil
}
