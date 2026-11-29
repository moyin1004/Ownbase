package engine

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
)

type readWorkspace struct {
	root   *os.Root
	db     *sql.DB
	tx     *sql.Tx
	unlock func() error
}

func openReadWorkspace(ctx context.Context, path string) (*readWorkspace, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	ws := &readWorkspace{root: root}
	ok := false
	defer func() {
		if !ok {
			ws.close()
		}
	}()
	info, err := root.Lstat("ownbase.db")
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("工作区缺少有效的 ownbase.db")
	}
	ws.unlock, err = lockWorkspace(filepath.Join(path, ".ownbase.lock"))
	if err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: filepath.Join(path, "ownbase.db"), RawQuery: "mode=ro"}).String()
	ws.db, err = sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	ws.tx, err = ws.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	ok = true
	return ws, nil
}

func (w *readWorkspace) close() {
	if w.tx != nil {
		_ = w.tx.Rollback()
	}
	if w.db != nil {
		_ = w.db.Close()
	}
	if w.unlock != nil {
		_ = w.unlock()
	}
	_ = w.root.Close()
}
