package engine

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupRestoresNativeFormulaAndProtectsWorkspace(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	e, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.SeedDemo(); err != nil {
		t.Fatal(err)
	}
	old, err := e.State()
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "backup.zip")
	if _, err := Backup(ctx, source, backup); err == nil {
		t.Fatal("backed up a workspace while its writer held the lock")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := Backup(ctx, source, backup); err != nil {
		t.Fatal(err)
	}
	if _, err := Backup(ctx, source, backup); err == nil {
		t.Fatal("overwrote an existing backup")
	}
	if _, err := Restore(ctx, backup, source); err == nil {
		t.Fatal("overwrote source workspace")
	}
	dest := filepath.Join(t.TempDir(), "restore")
	if _, err := Restore(ctx, backup, dest); err != nil {
		t.Fatal(err)
	}
	newWorkspace, err := Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer newWorkspace.Close()
	state, err := newWorkspace.State()
	if err != nil {
		t.Fatal(err)
	}
	oldJSON, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	newJSON, err := json.Marshal(state)
	if err != nil || string(oldJSON) != string(newJSON) {
		t.Fatal("restored records, relation ordering, formulas or notes differ", err)
	}
}

func TestRestoreRejectsBrokenPackagesWithoutPublishing(t *testing.T) {
	ctx := context.Background()
	source := t.TempDir()
	workspace, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.SeedDemo(); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Close(); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "backup.zip")
	manifest, err := Backup(ctx, source, backup)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"checksum", "duplicate", "unsafe-path", "missing-note", "future-version"} {
		t.Run(name, func(t *testing.T) {
			archive, expected := rewriteTestBackup(t, backup, manifest, name)
			destination := filepath.Join(t.TempDir(), "restore")
			_, err := Restore(ctx, archive, destination)
			if err == nil || !strings.Contains(err.Error(), expected) {
				t.Fatalf("expected %q, got %v", expected, err)
			}
			if _, err := os.Lstat(destination); !os.IsNotExist(err) {
				t.Fatal("restore published a failing workspace")
			}
		})
	}
}

func rewriteTestBackup(t *testing.T, backup string, manifest BackupManifest, scenario string) (string, string) {
	t.Helper()
	input, err := zip.OpenReader(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	outName := filepath.Join(t.TempDir(), "edited.zip")
	out, err := os.Create(outName)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	writer := zip.NewWriter(out)
	appendFile := func(name string, body []byte) {
		f, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	manifest.Entries = append([]BackupEntry{}, manifest.Entries...)
	expect := map[string]string{
		"checksum": "哈希", "duplicate": "重复文件", "unsafe-path": "无效路径",
		"missing-note": "缺少文件", "future-version": "版本不支持",
	}[scenario]
	for _, f := range input.File {
		if f.Name == backupManifest {
			continue
		}
		entry, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(entry)
		entry.Close()
		if err != nil {
			t.Fatal(err)
		}
		if f.Name == "database/records.json" && scenario == "checksum" {
			data[0] = 'x' // Recalculate ZIP CRC while leaving the manifest hash untouched.
		}
		if f.Name == "database/records.json" && scenario == "missing-note" {
			var rows []map[string]any
			if err := json.Unmarshal(data, &rows); err != nil {
				t.Fatal(err)
			}
			rows[0]["note_id"] = strings.Repeat("f", 32)
			data, err = json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			for i := range manifest.Entries {
				item := &manifest.Entries[i]
				if item.Path == f.Name {
					item.Bytes = int64(len(data))
					item.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
				}
			}
		}
		appendFile(f.Name, data)
		if f.Name == "database/records.json" && scenario == "duplicate" {
			appendFile(f.Name, data)
		}
	}
	if scenario == "unsafe-path" {
		appendFile("../outside.md", []byte("unlisted"))
	}
	if scenario == "future-version" {
		manifest.SchemaVersion++
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	appendFile(backupManifest, encoded)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return outName, expect
}
