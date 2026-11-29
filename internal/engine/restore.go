package engine

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"ownbase/internal/localfs"
)

type workspaceArchive struct {
	manifest BackupManifest
	files    map[string]*zip.File
}

func inspectBackup(input *zip.Reader) (workspaceArchive, error) {
	var archive workspaceArchive
	archive.files = make(map[string]*zip.File, len(input.File))
	for _, file := range input.File {
		name := file.Name
		limit := backupLimit(name)
		if name == backupManifest {
			limit = maxManifestSize
		} else if !requireArchivePath(name) {
			return archive, fmt.Errorf("备份包含无效路径 %q", name)
		}
		if !file.Mode().IsRegular() || file.UncompressedSize64 > uint64(limit) {
			return archive, fmt.Errorf("备份条目类型或大小无效 %s", name)
		}
		if _, ok := archive.files[name]; ok {
			return archive, fmt.Errorf("备份中存在重复文件 %s", name)
		}
		archive.files[name] = file
	}
	manifestFile := archive.files[backupManifest]
	if manifestFile == nil {
		return archive, errors.New("缺少备份清单")
	}
	manifest, err := manifestFile.Open()
	if err != nil {
		return archive, err
	}
	defer manifest.Close()
	decoder := json.NewDecoder(io.LimitReader(manifest, maxManifestSize+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&archive.manifest); err != nil {
		return archive, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return archive, errors.New("备份清单有多余数据或校验失败")
	}
	if archive.manifest.Format != backupFormat || archive.manifest.SchemaVersion != 1 {
		return archive, errors.New("备份格式或工作区版本不支持")
	}

	seen := make(map[string]bool, len(archive.manifest.Entries))
	for _, expected := range archive.manifest.Entries {
		file := archive.files[expected.Path]
		hash, err := hex.DecodeString(expected.SHA256)
		if seen[expected.Path] || !requireArchivePath(expected.Path) || file == nil ||
			expected.Bytes < 0 || uint64(expected.Bytes) != file.UncompressedSize64 ||
			err != nil || len(hash) != sha256.Size {
			return archive, fmt.Errorf("备份清单条目无效 %q", expected.Path)
		}
		if backupAssetPath.MatchString(expected.Path) && filepath.Base(expected.Path) != expected.SHA256 {
			return archive, fmt.Errorf("附件文件名与清单哈希不一致 %s", expected.Path)
		}
		seen[expected.Path] = true
	}
	if len(seen)+1 != len(archive.files) {
		return archive, errors.New("备份包含未列入清单的文件")
	}
	for _, table := range backupTables {
		if !seen[table.path()] {
			return archive, fmt.Errorf("缺少结构化表 %s", table.path())
		}
	}
	return archive, nil
}

// Restore creates a new workspace and publishes it only after verifying the
// entire package and opening the restored data with the normal engine.
func Restore(ctx context.Context, filename, destination string) (BackupManifest, error) {
	var empty BackupManifest
	zr, err := zip.OpenReader(filename)
	if err != nil {
		if zr != nil {
			zr.Close()
		}
		return empty, err
	}
	defer zr.Close()
	archive, err := inspectBackup(&zr.Reader)
	if err != nil {
		return empty, err
	}
	destination, err = filepath.Abs(destination)
	if err != nil {
		return empty, err
	}
	if _, err = os.Lstat(destination); err == nil {
		return empty, errors.New("恢复目标已存在，请使用新目录")
	} else if !os.IsNotExist(err) {
		return empty, err
	}
	parent := filepath.Dir(destination)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return empty, err
	}
	stage, err := os.MkdirTemp(parent, ".ownbase-restore-*")
	if err != nil {
		return empty, err
	}
	defer os.RemoveAll(stage)

	for _, entry := range archive.manifest.Entries {
		if err := archive.extract(ctx, stage, entry); err != nil {
			return empty, err
		}
	}
	if err := rebuildWorkspace(ctx, stage, archive.manifest); err != nil {
		return empty, err
	}
	// database/ contains the portable input, already loaded into SQLite.
	if err := os.RemoveAll(filepath.Join(stage, "database")); err != nil {
		return empty, err
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err := localfs.Publish(stage, destination); err != nil {
		return empty, fmt.Errorf("交付恢复目录: %w", err)
	}
	return archive.manifest, nil
}

func (a workspaceArchive) extract(ctx context.Context, stage string, entry BackupEntry) error {
	file := a.files[entry.Path]
	input, err := file.Open()
	if err != nil {
		return err
	}
	defer input.Close()
	name := filepath.Join(stage, filepath.FromSlash(entry.Path))
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	reader := contextReader{ctx, input}
	count, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(reader, entry.Bytes+1))
	if err := errors.Join(err, out.Sync(), out.Close()); err != nil {
		return fmt.Errorf("解包 %s: %w", entry.Path, err)
	}
	if count != entry.Bytes || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
		return fmt.Errorf("备份文件大小或哈希不匹配 %s", entry.Path)
	}
	return nil
}

func rebuildWorkspace(ctx context.Context, stage string, manifest BackupManifest) error {
	root, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := validateSourceArchive(root, manifest.Entries); err != nil {
		return err
	}
	// Reindex may normally normalize externally edited Markdown. Check
	// beforehand so a restore never rewrites notes from the backup.
	if _, err := validateBackupNotes(root); err != nil {
		return err
	}
	workspace, err := Open(stage)
	if err != nil {
		return err
	}
	err = restoreTables(ctx, workspace, root)
	return errors.Join(err, workspace.Close())
}

func restoreTables(ctx context.Context, workspace *Engine, root *os.Root) error {
	tx, err := workspace.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range backupTables {
		if err := restoreTable(ctx, tx, root, table); err != nil {
			return err
		}
	}
	if err := validateBackupReferences(ctx, tx, root); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	data, err := workspace.load()
	if err != nil {
		return err
	}
	if err := validateFields(data); err != nil {
		return fmt.Errorf("恢复后的字段定义不一致: %w", err)
	}
	var integrity string
	if err := workspace.db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("恢复后的 SQLite 完整性检查失败: %s", integrity)
	}
	return nil
}

func restoreTable(ctx context.Context, tx *sql.Tx, root *os.Root, table backupTable) error {
	file, err := root.Open(table.path())
	if err != nil {
		return err
	}
	defer file.Close()
	return readTable(ctx, tx, file, table)
}
