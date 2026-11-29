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
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"ownbase/internal/localfs"
)

const (
	backupFormat    = "ownbase.workspace-backup.v1"
	backupManifest  = "manifest.json"
	maxManifestSize = 64 << 20
	maxTableSize    = 2 << 30
)

var (
	backupAssetPath    = regexp.MustCompile(`^assets/[a-f0-9]{64}$`)
	backupNotePath     = regexp.MustCompile(`^notes/[a-f0-9]{32}\.md$`)
	backupResponsePath = regexp.MustCompile(`^source/notion/responses/[a-z_]+/(?:[a-f0-9]{32}/)?(?:[a-f0-9]{64}/)?[0-9]+\.json$`)
	backupReportPath   = regexp.MustCompile(`^reports/[a-z0-9_-]+\.json$`)
)

type BackupEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type BackupManifest struct {
	Format        string        `json:"format"`
	SchemaVersion int           `json:"schema_version"`
	Entries       []BackupEntry `json:"entries"`
}

func backupLimit(path string) int64 {
	for _, table := range backupTables {
		if path == table.path() {
			return maxTableSize
		}
	}
	switch {
	case backupNotePath.MatchString(path):
		return 4 << 20
	case backupAssetPath.MatchString(path):
		return 512 << 20
	case path == "import-report.json", path == "source/notion/report.json",
		backupResponsePath.MatchString(path), backupReportPath.MatchString(path):
		return 64 << 20
	default:
		return 0
	}
}

type archiveWriter struct {
	zip      *zip.Writer
	manifest BackupManifest
}

func (a *archiveWriter) add(path string, write func(io.Writer) error) error {
	entry, err := a.zip.Create(path)
	if err != nil {
		return err
	}
	hash := sha256.New()
	limited := &boundedWriter{out: io.MultiWriter(entry, hash), limit: backupLimit(path)}
	if err := write(limited); err != nil {
		return fmt.Errorf("备份 %s: %w", path, err)
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if backupAssetPath.MatchString(path) && digest != filepath.Base(path) {
		return fmt.Errorf("附件内容与文件名中的哈希不匹配 %s", path)
	}
	a.manifest.Entries = append(a.manifest.Entries, BackupEntry{Path: path, SHA256: digest, Bytes: limited.written})
	return nil
}

type boundedWriter struct {
	out            io.Writer
	limit, written int64
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.limit-w.written {
		return 0, errors.New("超出备份条目大小上限")
	}
	n, err := w.out.Write(p)
	w.written += int64(n)
	return n, err
}

// Backup exports the on-disk authority with the workspace lock held. It opens
// SQLite read-only and does not reindex or rewrite the source notes.
func Backup(ctx context.Context, workspace, destination string) (BackupManifest, error) {
	var empty BackupManifest
	reader, err := openReadWorkspace(ctx, workspace)
	if err != nil {
		return empty, err
	}
	defer reader.close()
	root, tx := reader.root, reader.tx
	paths, err := backupPaths(root)
	if err != nil {
		return empty, err
	}
	noteHashes, err := validateBackupNotes(root)
	if err != nil {
		return empty, err
	}

	version, err := backupSchemaVersion(ctx, tx)
	if err != nil {
		return empty, err
	}
	if err := validateBackupReferences(ctx, tx, root); err != nil {
		return empty, err
	}

	destination, err = filepath.Abs(destination)
	if err != nil {
		return empty, err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return empty, err
	}
	temp, err := os.CreateTemp(filepath.Dir(destination), ".ownbase-backup-*")
	if err != nil {
		return empty, err
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	zipWriter := zip.NewWriter(temp)
	writer := archiveWriter{zip: zipWriter, manifest: BackupManifest{Format: backupFormat, SchemaVersion: version}}
	for _, table := range backupTables {
		if err := writer.add(table.path(), func(out io.Writer) error {
			return writeTable(ctx, tx, out, table)
		}); err != nil {
			return empty, err
		}
	}
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		if err := writer.add(path, func(out io.Writer) error {
			input, err := root.Open(path)
			if err != nil {
				return err
			}
			defer input.Close()
			_, err = io.Copy(out, contextReader{ctx, input})
			return err
		}); err != nil {
			return empty, err
		}
	}
	for _, entry := range writer.manifest.Entries {
		if backupNotePath.MatchString(entry.Path) && noteHashes[entry.Path] != entry.SHA256 {
			return empty, fmt.Errorf("备份期间笔记发生变化 %s", entry.Path)
		}
	}
	if err := validateSourceArchive(root, writer.manifest.Entries); err != nil {
		return empty, err
	}

	manifest, err := zipWriter.Create(backupManifest)
	if err != nil {
		return empty, err
	}
	if err := json.NewEncoder(&boundedWriter{out: manifest, limit: maxManifestSize}).Encode(writer.manifest); err != nil {
		return empty, err
	}
	if err := zipWriter.Close(); err != nil {
		return empty, err
	}
	if err := errors.Join(temp.Sync(), temp.Close(), tx.Commit()); err != nil {
		return empty, err
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	if err := localfs.Publish(temp.Name(), destination); err != nil {
		return empty, fmt.Errorf("保存备份: %w", err)
	}
	return writer.manifest, nil
}

func backupSchemaVersion(ctx context.Context, tx *sql.Tx) (int, error) {
	var count, version int
	err := tx.QueryRowContext(ctx, "SELECT count(*),COALESCE(max(version),0) FROM schema_version").Scan(&count, &version)
	if err != nil {
		return 0, err
	}
	if count != 1 || version != 1 {
		return 0, fmt.Errorf("备份不支持此工作区 schema 版本 %d", version)
	}
	return version, nil
}

func backupPaths(root *os.Root) ([]string, error) {
	var paths []string
	for _, base := range []string{"notes", "assets", "source/notion", "reports", "import-report.json"} {
		if _, err := root.Lstat(base); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		err := fs.WalkDir(root.FS(), base, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			if !entry.Type().IsRegular() || backupLimit(path) == 0 {
				return fmt.Errorf("工作区包含无法归档的条目 %s", path)
			}
			paths = append(paths, path)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(paths)
	return paths, nil
}

type contextReader struct {
	ctx context.Context
	in  io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.in.Read(p)
}

// requireArchivePath accepts the canonical, portable subset used by this
// format and excludes absolute paths, dot segments and alternate separators.
func requireArchivePath(path string) bool {
	return fs.ValidPath(path) && !strings.ContainsRune(path, '\\') && backupLimit(path) != 0
}
