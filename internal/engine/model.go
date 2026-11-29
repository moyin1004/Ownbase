package engine

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
)

var ErrNotFound = errors.New("not found")
var ErrConflict = errors.New("文件已被修改，请重新打开后再保存")

type Engine struct {
	mu     sync.Mutex
	db     *sql.DB
	root   string
	unlock func() error
}

type Collection struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type FieldConfig struct {
	NotionType         string `json:"notionType,omitempty"`
	TargetCollectionID string `json:"targetCollectionId,omitempty"`
	Multiple           bool   `json:"multiple,omitempty"`
	InverseFieldID     string `json:"inverseFieldId,omitempty"`
	RelationFieldID    string `json:"relationFieldId,omitempty"`
	TargetFieldID      string `json:"targetFieldId,omitempty"`
	Aggregation        string `json:"aggregation,omitempty"`
	Expression         string `json:"expression,omitempty"`
}

type Field struct {
	ID                string      `json:"id"`
	CollectionID      string      `json:"collectionId"`
	Name              string      `json:"name"`
	Kind              string      `json:"kind"`
	Config            FieldConfig `json:"config"`
	DisplayExpression string      `json:"displayExpression,omitempty"`
}

type Record struct {
	ID           string `json:"id"`
	CollectionID string `json:"collectionId"`
	Title        string `json:"title"`
	NoteID       string `json:"noteId,omitempty"`
}

type Edge struct {
	FieldID  string `json:"fieldId"`
	SourceID string `json:"sourceId"`
	TargetID string `json:"targetId"`
}

type Cell struct {
	SourceStatus string `json:"sourceStatus,omitempty"`
	Value        any    `json:"value"`
	Error        string `json:"error,omitempty"`
}

type Snapshot struct {
	Collections []Collection              `json:"collections"`
	Fields      []Field                   `json:"fields"`
	Records     []Record                  `json:"records"`
	Edges       []Edge                    `json:"edges"`
	Values      map[string]map[string]any `json:"-"`
}

type State struct {
	Snapshot
	Cells map[string]map[string]Cell `json:"cells"`
	Notes []Note                     `json:"notes"`
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func validName(name string) error {
	if len(name) == 0 || len(name) > 240 {
		return fmt.Errorf("名称不能为空且不能超过 240 字节")
	}
	return nil
}

func (s *Snapshot) field(id string) (Field, bool) {
	for _, f := range s.Fields {
		if f.ID == id {
			return f, true
		}
	}
	return Field{}, false
}

func (s *Snapshot) record(id string) (Record, bool) {
	for _, r := range s.Records {
		if r.ID == id {
			return r, true
		}
	}
	return Record{}, false
}

func (s *Snapshot) collection(id string) bool {
	for _, c := range s.Collections {
		if c.ID == id {
			return true
		}
	}
	return false
}
