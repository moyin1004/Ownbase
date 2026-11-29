package engine

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// NotionSeed represents the local projection of a verified capture. Source
// objects and cells retain structured JSON independently of their display.
type NotionSeed struct {
	Collections []Collection
	Fields      []Field
	Records     []Record
	Edges       []Edge
	Notes       []ImportedNote
	Objects     []ImportedObject
	Cells       []ImportedCell
}

type ImportedNote struct {
	Note
	SourceURL string
	ReadOnly  bool
}

type ImportedObject struct {
	Kind, ID string
	JSON     json.RawMessage
}

type ImportedCell struct {
	RecordID, FieldID, Status, Message string
	Source, Display                    json.RawMessage
}

// SeedNotion is called on an unpublished staging workspace. The caller
// publishes it only after all files, SQL writes, and checks have succeeded.
func (e *Engine) SeedNotion(seed NotionSeed) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	for _, input := range seed.Notes {
		note, err := normalizeNotionNote(input)
		if err != nil {
			return fmt.Errorf("读取 Notion 页面 %s 的 Markdown: %w", input.ID, err)
		}
		if _, err := e.writeNote(note, ""); err != nil {
			return fmt.Errorf("写入 Notion 页面 %s: %w", note.ID, err)
		}
	}
	if err := e.reindex(); err != nil {
		return err
	}

	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeNotionSeed(tx, seed); err != nil {
		return err
	}
	return tx.Commit()
}

// Some Notion blocks expand into more than one top-level Markdown block.
// Preserve source IDs and assign deterministic IDs to any added fragments.
func normalizeNotionNote(input ImportedNote) (Note, error) {
	note := input.Note
	counter := 0
	blockIDs := make(map[string]bool, len(note.Blocks))
	for _, block := range note.Blocks {
		blockIDs[block.ID] = true
	}
	nextID := func() string {
		for {
			counter++
			id := digest([]byte(fmt.Sprintf("notion-block:%s:%d", note.ID, counter)))[:32]
			if !blockIDs[id] {
				blockIDs[id] = true
				return id
			}
		}
	}
	blocks, err := parseBlocksWithID(serializeBlocks(note.Blocks), nextID)
	if err != nil {
		return note, err
	}
	note.Blocks = blocks
	note.metadata = map[string]any{"notion_url": input.SourceURL, "notion_read_only": input.ReadOnly}
	return note, nil
}

func writeNotionSeed(tx *sql.Tx, seed NotionSeed) error {
	for _, item := range seed.Collections {
		if _, err := tx.Exec("INSERT INTO collections(id,name) VALUES(?,?)", item.ID, item.Name); err != nil {
			return err
		}
	}
	for _, item := range seed.Fields {
		cfg, err := json.Marshal(item.Config)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO fields(id,collection_id,name,kind,config) VALUES(?,?,?,?,?)",
			item.ID, item.CollectionID, item.Name, item.Kind, string(cfg)); err != nil {
			return err
		}
	}
	for _, item := range seed.Records {
		if _, err := tx.Exec("INSERT INTO records(id,collection_id,title,note_id) VALUES(?,?,?,NULLIF(?,''))",
			item.ID, item.CollectionID, item.Title, item.NoteID); err != nil {
			return err
		}
	}
	positions := map[[2]string]int{}
	for _, item := range seed.Edges {
		key := [2]string{item.FieldID, item.SourceID}
		if _, err := tx.Exec("INSERT INTO relation_edges(field_id,source_id,target_id,position) VALUES(?,?,?,?)",
			item.FieldID, item.SourceID, item.TargetID, positions[key]); err != nil {
			return err
		}
		positions[key]++
	}
	for _, item := range seed.Objects {
		if _, err := tx.Exec("INSERT INTO notion_objects(kind,id,source_json) VALUES(?,?,?)", item.Kind, item.ID, string(item.JSON)); err != nil {
			return err
		}
	}
	for _, item := range seed.Cells {
		if _, err := tx.Exec("INSERT INTO notion_cells(record_id,field_id,status,message,source_json,display_json) VALUES(?,?,?,?,NULLIF(?,''),NULLIF(?,''))",
			item.RecordID, item.FieldID, item.Status, item.Message, string(item.Source), string(item.Display)); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) applyNotionCells(cells map[string]map[string]Cell) error {
	rows, err := e.db.Query("SELECT record_id,field_id,status,message,display_json FROM notion_cells")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var recordID, fieldID, status, message string
		var display sql.NullString
		if err := rows.Scan(&recordID, &fieldID, &status, &message, &display); err != nil {
			return err
		}
		cell := cells[recordID][fieldID]
		if display.Valid {
			// RawMessage preserves decimal/integer precision through the HTTP API.
			cell.Value = json.RawMessage(display.String)
		}
		cell.SourceStatus = status
		cell.Error = message
		cells[recordID][fieldID] = cell
	}
	return rows.Err()
}

func (e *Engine) OpenAsset(hash string) (*os.File, error) {
	if len(hash) != 64 {
		return nil, ErrNotFound
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return nil, ErrNotFound
	}
	root, err := os.OpenRoot(e.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	path := filepath.Join("assets", hash)
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrNotFound
	}
	return root.Open(path)
}
