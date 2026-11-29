package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

var noteLinkPattern = regexp.MustCompile(`^\./([a-f0-9]{32}\.md)(?:[#?].*)?$`)
var assetLinkPattern = regexp.MustCompile(`^\.\./(assets/[a-f0-9]{64})(?:[#?].*)?$`)

func requireBackupFile(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("工作区引用缺少文件 %s", name)
	}
	return nil
}

func validateBackupNotes(root *os.Root) (map[string]string, error) {
	entries := make(map[string]string)
	dir, err := root.Open("notes")
	if os.IsNotExist(err) {
		return entries, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	files, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	workspace := Engine{root: root.Name()}
	seenBlocks := map[string]bool{}
	for _, file := range files {
		filename := "notes/" + file.Name()
		if !backupNotePath.MatchString(filename) || !file.Type().IsRegular() {
			return nil, fmt.Errorf("笔记目录包含未识别的条目 %s", filename)
		}
		id := strings.TrimSuffix(file.Name(), ".md")
		note, err := workspace.readNote(id)
		if err != nil {
			return nil, fmt.Errorf("检查笔记 %s: %w", id, err)
		}
		if serializeBlocks(note.Blocks) != note.Body {
			return nil, fmt.Errorf("笔记 %s 尚未完成块 ID 整理，请先打开工作区同步文件", id)
		}
		for _, block := range note.Blocks {
			if seenBlocks[block.ID] {
				return nil, fmt.Errorf("笔记含重复块 ID %s", block.ID)
			}
			seenBlocks[block.ID] = true
		}
		body := []byte(note.Body)
		parsed := goldmark.New().Parser().Parse(text.NewReader(body))
		if err := ast.Walk(parsed, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if !entering {
				return ast.WalkContinue, nil
			}
			var dest []byte
			switch value := node.(type) {
			case *ast.Link:
				dest = value.Destination
			case *ast.Image:
				dest = value.Destination
			}
			for _, rule := range []struct {
				pattern *regexp.Regexp
				prefix  string
			}{
				{noteLinkPattern, "notes/"}, {assetLinkPattern, ""},
			} {
				if match := rule.pattern.FindSubmatch(dest); match != nil {
					if err := requireBackupFile(root, rule.prefix+string(match[1])); err != nil {
						return ast.WalkStop, err
					}
				}
			}
			return ast.WalkContinue, nil
		}); err != nil {
			return nil, fmt.Errorf("检查笔记 %s 的链接: %w", id, err)
		}
		entries[filename] = note.Hash
	}
	return entries, nil
}

func validateBackupReferences(ctx context.Context, tx *sql.Tx, root *os.Root) error {
	var count int
	err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&count)
	if err != nil {
		return err
	}
	if count != 0 {
		return fmt.Errorf("SQLite 中有 %d 条外键不一致", count)
	}

	err = tx.QueryRowContext(ctx, `
		SELECT count(*) FROM relation_edges AS e
		JOIN fields AS f ON e.field_id=f.id
		JOIN records AS src ON e.source_id=src.id
		JOIN records AS dst ON e.target_id=dst.id
		WHERE f.kind!='relation' OR f.collection_id!=src.collection_id
		   OR COALESCE(json_extract(f.config,'$.targetCollectionId'),'')!=dst.collection_id
	`).Scan(&count)
	if err != nil {
		return err
	}
	if count != 0 {
		return fmt.Errorf("有 %d 条关联指向不匹配的数据库", count)
	}

	rows, err := tx.QueryContext(ctx, "SELECT note_id FROM records WHERE note_id IS NOT NULL")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if !idPattern.MatchString(id) {
			return errors.New("数据库记录含无效笔记 ID")
		}
		if err := requireBackupFile(root, "notes/"+id+".md"); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Captured Notion responses are part of the workspace evidence. Recheck the
// original manifest bindings in addition to the outer archive checksums.
func validateSourceArchive(root *os.Root, entries []BackupEntry) error {
	const capturePath = "source/notion/report.json"
	index := make(map[string]BackupEntry, len(entries))
	for _, e := range entries {
		index[e.Path] = e
	}
	capture, hasCapture := index[capturePath]
	if _, ok := index["import-report.json"]; ok {
		if !hasCapture {
			return errors.New("导入报告缺少对应的 Notion 采集清单")
		}
		var imported struct {
			CaptureSHA256 string `json:"capture_sha256"`
		}
		if err := decodeEvidence(root, "import-report.json", &imported); err != nil {
			return err
		}
		if imported.CaptureSHA256 != capture.SHA256 {
			return errors.New("导入报告所指采集清单哈希不一致")
		}
	}
	if !hasCapture {
		for name := range index {
			if backupResponsePath.MatchString(name) {
				return errors.New("Notion 响应缺少采集清单")
			}
		}
		return nil
	}
	var source struct {
		Format string `json:"format"`
		Reads  []struct {
			Files []BackupEntry `json:"files"`
		} `json:"reads"`
		Attachments []struct {
			File *BackupEntry `json:"file"`
		} `json:"attachments"`
	}
	if err := decodeEvidence(root, capturePath, &source); err != nil {
		return err
	}
	if source.Format != "ownbase.notion-capture.v1" {
		return errors.New("Notion 采集清单版本不受支持")
	}
	seen := make(map[string]bool)
	for _, read := range source.Reads {
		for _, captured := range read.Files {
			name := "source/notion/" + captured.Path
			if !backupResponsePath.MatchString(name) || seen[name] || !sameEvidence(index[name], captured) {
				return fmt.Errorf("Notion 响应在采集清单中缺失、重复或哈希不同 %s", path.Base(name))
			}
			seen[name] = true
		}
	}
	for name := range index {
		if backupResponsePath.MatchString(name) && !seen[name] {
			return fmt.Errorf("Notion 响应未列入采集清单 %s", name)
		}
	}
	for _, asset := range source.Attachments {
		if asset.File == nil {
			continue // The source report records the original acquisition gap.
		}
		captured := *asset.File
		if !backupAssetPath.MatchString(captured.Path) || !sameEvidence(index[captured.Path], captured) {
			return fmt.Errorf("Notion 采集清单引用的附件缺失或哈希不同 %s", path.Base(captured.Path))
		}
	}
	return nil
}

func sameEvidence(stored, expected BackupEntry) bool {
	return stored.Path != "" && stored.SHA256 == expected.SHA256 && stored.Bytes == expected.Bytes
}

func decodeEvidence(root *os.Root, path string, out any) error {
	file, err := root.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, backupLimit(path)+1))
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("读取来源证据 %s: %w", path, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("来源证据含额外数据 %s", path)
	}
	return nil
}
