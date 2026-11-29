package engine

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

func Open(root string) (*Engine, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Join(root, "notes"), 0700); err != nil {
		return nil, err
	}
	unlock, err := lockWorkspace(filepath.Join(root, ".ownbase.lock"))
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			_ = unlock()
		}
	}()
	db, err := sql.Open("sqlite", filepath.Join(root, "ownbase.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	var version int
	if err = db.QueryRow("SELECT version FROM schema_version").Scan(&version); err != nil || version != 1 {
		db.Close()
		return nil, fmt.Errorf("不支持的数据版本 %d: %v", version, err)
	}
	e := &Engine{db: db, root: root, unlock: unlock}
	if err = e.reindex(); err != nil {
		db.Close()
		return nil, err
	}
	success = true
	return e, nil
}

func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	err := e.db.Close()
	if e.unlock != nil {
		unlockErr := e.unlock()
		e.unlock = nil
		if err == nil {
			err = unlockErr
		}
	}
	return err
}

func (e *Engine) load() (*Snapshot, error) {
	s := &Snapshot{Collections: []Collection{}, Fields: []Field{}, Records: []Record{}, Edges: []Edge{}, Values: map[string]map[string]any{}}
	rows, err := e.db.Query("SELECT id,name FROM collections ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c Collection
		if err = rows.Scan(&c.ID, &c.Name); err != nil {
			rows.Close()
			return nil, err
		}
		s.Collections = append(s.Collections, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = e.db.Query("SELECT id,collection_id,name,kind,config FROM fields ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f Field
		var config string
		if err = rows.Scan(&f.ID, &f.CollectionID, &f.Name, &f.Kind, &config); err != nil {
			rows.Close()
			return nil, err
		}
		if err = json.Unmarshal([]byte(config), &f.Config); err != nil {
			rows.Close()
			return nil, err
		}
		s.Fields = append(s.Fields, f)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = e.db.Query("SELECT id,collection_id,title,COALESCE(note_id,'') FROM records ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r Record
		if err = rows.Scan(&r.ID, &r.CollectionID, &r.Title, &r.NoteID); err != nil {
			rows.Close()
			return nil, err
		}
		s.Records = append(s.Records, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = e.db.Query("SELECT record_id,field_id,value_json FROM field_values")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var rid, fid, raw string
		if err = rows.Scan(&rid, &fid, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		var v any
		if err = json.Unmarshal([]byte(raw), &v); err != nil {
			rows.Close()
			return nil, err
		}
		if s.Values[rid] == nil {
			s.Values[rid] = map[string]any{}
		}
		s.Values[rid][fid] = v
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = e.db.Query("SELECT field_id,source_id,target_id FROM relation_edges ORDER BY position,target_id,rowid")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var edge Edge
		if err = rows.Scan(&edge.FieldID, &edge.SourceID, &edge.TargetID); err != nil {
			rows.Close()
			return nil, err
		}
		s.Edges = append(s.Edges, edge)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (e *Engine) State() (*State, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Reconcile external file edits before exposing any projection.
	if err := e.reindex(); err != nil {
		return nil, err
	}
	s, err := e.load()
	if err != nil {
		return nil, err
	}
	notes, err := e.listNotes()
	if err != nil {
		return nil, err
	}
	titles := map[string]string{}
	for _, n := range notes {
		titles[n.ID] = n.Title
	}
	for i := range s.Records {
		r := &s.Records[i]
		if r.NoteID != "" {
			if title, ok := titles[r.NoteID]; ok {
				r.Title = title
			}
		}
	}
	eval := newEvaluator(s, time.Now())
	cells := map[string]map[string]Cell{}
	for _, r := range s.Records {
		cells[r.ID] = map[string]Cell{}
		for _, f := range s.Fields {
			if f.CollectionID == r.CollectionID {
				cells[r.ID][f.ID] = eval.cell(r.ID, f.ID)
			}
		}
	}
	for i := range s.Fields {
		f := &s.Fields[i]
		if f.Kind == "formula" {
			f.DisplayExpression = displayExpression(f.Config.Expression, s)
		}
	}
	if err = e.applyNotionCells(cells); err != nil {
		return nil, err
	}
	return &State{Snapshot: *s, Cells: cells, Notes: notes}, nil
}

func (e *Engine) CreateCollection(name string) (Collection, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	name = strings.TrimSpace(name)
	if err := validName(name); err != nil {
		return Collection{}, err
	}
	c := Collection{ID: newID(), Name: name}
	_, err := e.db.Exec("INSERT INTO collections(id,name) VALUES(?,?)", c.ID, c.Name)
	return c, err
}

func (e *Engine) SaveField(f Field) (Field, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, err := e.load()
	if err != nil {
		return f, err
	}
	if f.Config.NotionType != "" {
		return f, fmt.Errorf("Notion 字段由导入流程创建")
	}
	f.Name = strings.TrimSpace(f.Name)
	if err = validName(f.Name); err != nil {
		return f, err
	}
	if !s.collection(f.CollectionID) {
		return f, ErrNotFound
	}
	if f.ID == "" {
		f.ID = newID()
		s.Fields = append(s.Fields, f)
	} else {
		old, ok := s.field(f.ID)
		if !ok {
			return f, ErrNotFound
		}
		if old.Config.NotionType != "" {
			return f, fmt.Errorf("不能修改导入的 Notion 字段定义")
		}
		if old.CollectionID != f.CollectionID || old.Kind != f.Kind {
			return f, fmt.Errorf("不能更改字段所属数据库或类型")
		}
		for i := range s.Fields {
			if s.Fields[i].ID == f.ID {
				s.Fields[i] = f
			}
		}
	}
	for _, other := range s.Fields {
		if other.ID != f.ID && other.CollectionID == f.CollectionID && other.Name == f.Name {
			return f, fmt.Errorf("字段名已存在")
		}
	}
	if f.Kind == "formula" {
		f.Config.Expression, err = bindExpression(f.Config.Expression, f.CollectionID, s)
		if err != nil {
			return f, err
		}
		for i := range s.Fields {
			if s.Fields[i].ID == f.ID {
				s.Fields[i] = f
			}
		}
	}
	if err = validateFields(s); err != nil {
		return f, err
	}
	// Changing an established relation's target/direction would reinterpret existing edges.
	var oldConfig string
	err = e.db.QueryRow("SELECT config FROM fields WHERE id=?", f.ID).Scan(&oldConfig)
	if err == nil && f.Kind == "relation" {
		var old FieldConfig
		json.Unmarshal([]byte(oldConfig), &old)
		if old.TargetCollectionID != f.Config.TargetCollectionID || old.InverseFieldID != f.Config.InverseFieldID {
			return f, fmt.Errorf("已有关系不能更换目标或方向，请创建新字段")
		}
		if !f.Config.Multiple {
			counts := map[string]int{}
			for _, edge := range s.Edges {
				if edge.FieldID == f.ID {
					counts[edge.SourceID]++
					if counts[edge.SourceID] > 1 {
						return f, fmt.Errorf("已有多条关联，不能改为单选")
					}
				}
			}
		}
	}
	config, err := json.Marshal(f.Config)
	if err != nil {
		return f, err
	}
	_, err = e.db.Exec("INSERT INTO fields(id,collection_id,name,kind,config) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,config=excluded.config", f.ID, f.CollectionID, f.Name, f.Kind, string(config))
	return f, err
}

func (e *Engine) CreateRecord(collectionID, title string) (Record, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := validName(strings.TrimSpace(title)); err != nil {
		return Record{}, err
	}
	r := Record{ID: newID(), CollectionID: collectionID, Title: strings.TrimSpace(title)}
	_, err := e.db.Exec("INSERT INTO records(id,collection_id,title) VALUES(?,?,?)", r.ID, r.CollectionID, r.Title)
	return r, err
}

func (e *Engine) SaveRecord(id, title, noteID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := validName(strings.TrimSpace(title)); err != nil {
		return err
	}
	if noteID != "" {
		if _, err := e.readNote(noteID); err != nil {
			return err
		}
	}
	res, err := e.db.Exec("UPDATE records SET title=?,note_id=NULLIF(?,'') WHERE id=?", strings.TrimSpace(title), noteID, id)
	return changed(res, err)
}

func (e *Engine) DeleteRecord(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	res, err := e.db.Exec("DELETE FROM records WHERE id=?", id)
	return changed(res, err)
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (e *Engine) SetValue(recordID, fieldID string, value any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, err := e.load()
	if err != nil {
		return err
	}
	f, ok := s.field(fieldID)
	if !ok {
		return ErrNotFound
	}
	r, ok := s.record(recordID)
	if !ok {
		return ErrNotFound
	}
	if f.CollectionID != r.CollectionID {
		return fmt.Errorf("记录与字段不属于同一数据库")
	}
	if f.Config.NotionType != "" {
		return fmt.Errorf("导入的 Notion 属性目前以只读方式显示")
	}
	if f.Kind == "relation" {
		return e.setRelation(s, r, f, value)
	}
	if f.Kind == "formula" || f.Kind == "rollup" {
		return fmt.Errorf("计算字段不能手动赋值")
	}
	if value != nil {
		switch f.Kind {
		case "text":
			if _, ok := value.(string); !ok {
				return fmt.Errorf("文本字段需要字符串")
			}
		case "number":
			n, ok := value.(float64)
			if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
				return fmt.Errorf("数字字段需要有限数字")
			}
		case "checkbox":
			if _, ok := value.(bool); !ok {
				return fmt.Errorf("复选框需要布尔值")
			}
		case "date":
			v, ok := value.(string)
			if !ok {
				return fmt.Errorf("日期需要 YYYY-MM-DD")
			}
			if _, err = time.Parse("2006-01-02", v); err != nil {
				return fmt.Errorf("日期需要有效的 YYYY-MM-DD")
			}
		default:
			return fmt.Errorf("不支持的字段类型")
		}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = e.db.Exec("INSERT INTO field_values(record_id,field_id,collection_id,value_json) VALUES(?,?,?,?) ON CONFLICT(record_id,field_id) DO UPDATE SET value_json=excluded.value_json", r.ID, f.ID, r.CollectionID, string(raw))
	return err
}

func (e *Engine) setRelation(s *Snapshot, r Record, f Field, value any) error {
	if f.Config.InverseFieldID != "" {
		return fmt.Errorf("反向关联为只读，请编辑对应的正向关联")
	}
	items, ok := value.([]any)
	if !ok {
		return fmt.Errorf("关联值需要记录 ID 数组，清空使用 []")
	}
	if !f.Config.Multiple && len(items) > 1 {
		return fmt.Errorf("该关联只允许一条记录")
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, v := range items {
		id, ok := v.(string)
		if !ok || seen[id] {
			return fmt.Errorf("关联 ID 无效或重复")
		}
		target, ok := s.record(id)
		if !ok || target.CollectionID != f.Config.TargetCollectionID {
			return fmt.Errorf("关联目标不存在或不属于目标数据库")
		}
		seen[id] = true
		ids = append(ids, id)
	}
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM relation_edges WHERE field_id=? AND source_id=?", f.ID, r.ID); err != nil {
		return err
	}
	for i, id := range ids {
		if _, err = tx.Exec("INSERT INTO relation_edges(field_id,source_id,target_id,position) VALUES(?,?,?,?)", f.ID, r.ID, id, i); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (e *Engine) DeleteField(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, err := e.load()
	if err != nil {
		return err
	}
	field, ok := s.field(id)
	if !ok {
		return ErrNotFound
	}
	if field.Config.NotionType != "" {
		return fmt.Errorf("不能删除导入的 Notion 字段定义")
	}
	next := []Field{}
	for _, f := range s.Fields {
		if f.ID != id {
			next = append(next, f)
		}
	}
	s.Fields = next
	if err = validateFields(s); err != nil {
		return fmt.Errorf("字段仍被依赖，请先修改依赖字段: %w", err)
	}
	res, err := e.db.Exec("DELETE FROM fields WHERE id=?", id)
	return changed(res, err)
}
