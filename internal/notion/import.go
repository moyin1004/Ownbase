package notion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"ownbase/internal/engine"
	"ownbase/internal/localfs"
)

const maxArchiveJSON = 64 << 20

type ImportReport struct {
	Format           string  `json:"format"`
	CaptureSHA256    string  `json:"capture_sha256"`
	Notes            int     `json:"notes"`
	Collections      int     `json:"collections"`
	Fields           int     `json:"fields"`
	Records          int     `json:"records"`
	Relations        int     `json:"relations"`
	Attachments      int     `json:"attachments"`
	Issues           []Issue `json:"issues"`
	LosslessVerified bool    `json:"lossless_verified"`
	Reused           bool    `json:"-"`
}

type capturedResponse struct {
	read CaptureRead
	data []json.RawMessage
}

type capturedData struct {
	responses map[captureTask]capturedResponse
	assets    map[string]string
	issues    []Issue
}

// Import installs a new workspace from a disk capture. The capture remains
// available in the new workspace, including parts that have no editable model.
func Import(ctx context.Context, captureDir, destination string) (ImportReport, error) {
	report := ImportReport{Format: "ownbase.notion-import.v1", Issues: []Issue{}}
	archive, err := os.OpenRoot(captureDir)
	if err != nil {
		return report, err
	}
	defer archive.Close()
	manifest, capture, err := loadCaptureManifest(archive)
	if err != nil {
		return report, err
	}
	sum := sha256.Sum256(manifest)
	report.CaptureSHA256 = hex.EncodeToString(sum[:])

	destination, err = filepath.Abs(destination)
	if err != nil {
		return report, err
	}
	if _, err = os.Lstat(destination); err == nil {
		return existingImport(destination, report.CaptureSHA256)
	} else if !os.IsNotExist(err) {
		return report, err
	}
	parent := filepath.Dir(destination)
	if err = os.MkdirAll(parent, 0700); err != nil {
		return report, err
	}
	stage, err := os.MkdirTemp(parent, ".ownbase-import-*")
	if err != nil {
		return report, err
	}
	defer os.RemoveAll(stage)

	source := filepath.Join(stage, "source", "notion")
	if err = os.MkdirAll(source, 0700); err != nil {
		return report, err
	}
	data, err := readCapture(ctx, archive, capture, stage)
	if err != nil {
		return report, err
	}
	if err = writeAtomic(filepath.Join(source, "report.json"), manifest); err != nil {
		return report, err
	}
	seed, err := projectCapture(ctx, data)
	if err != nil {
		return report, err
	}
	if len(seed.Notes) == 0 && len(seed.Collections) == 0 {
		return report, errors.New("没有取得可导入的页面或数据源")
	}
	report.Issues = data.issues
	report.Notes, report.Collections = len(seed.Notes), len(seed.Collections)
	report.Fields, report.Records, report.Relations = len(seed.Fields), len(seed.Records), len(seed.Edges)
	report.Attachments = len(data.assets)
	workspace, err := engine.Open(stage)
	if err != nil {
		return report, err
	}
	err = workspace.SeedNotion(seed)
	if closeErr := workspace.Close(); err != nil || closeErr != nil {
		return report, errors.Join(err, closeErr)
	}
	jsonReport, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return report, err
	}
	if err = writeAtomic(filepath.Join(stage, "import-report.json"), append(jsonReport, '\n')); err != nil {
		return report, err
	}
	if err = ctx.Err(); err != nil {
		return report, err
	}
	if err = localfs.Publish(stage, destination); err != nil {
		return report, fmt.Errorf("发布导入工作区: %w", err)
	}
	return report, nil
}

func existingImport(destination, digest string) (ImportReport, error) {
	var prior ImportReport
	root, err := os.OpenRoot(destination)
	if err != nil {
		return prior, fmt.Errorf("目标存在且无法打开: %w", err)
	}
	defer root.Close()
	body, err := readCaptureFile(root, "import-report.json", maxArchiveJSON)
	if err == nil && json.Unmarshal(body, &prior) == nil &&
		prior.Format == "ownbase.notion-import.v1" && prior.CaptureSHA256 == digest {
		prior.Reused = true
		return prior, nil
	}
	return prior, errors.New("目标目录已存在，导入需要新目录")
}

func loadCaptureManifest(root *os.Root) ([]byte, CaptureReport, error) {
	body, capture, err := readCaptureManifest(root)
	if err == nil && capture.FinishedAt.IsZero() {
		return nil, capture, errors.New("采集尚未结束")
	}
	return body, capture, err
}

func readCaptureManifest(root *os.Root) ([]byte, CaptureReport, error) {
	var capture CaptureReport
	body, err := readCaptureFile(root, "report.json", maxArchiveJSON)
	if err != nil {
		return nil, capture, err
	}
	if err := json.Unmarshal(body, &capture); err != nil {
		return nil, capture, err
	}
	if capture.Format != "ownbase.notion-capture.v1" || len(capture.Reads) == 0 {
		return nil, capture, errors.New("采集清单的格式不支持或没有读取记录")
	}
	return body, capture, nil
}

func readCaptureFile(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := openArchiveFile(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("归档文件超过读取上限 %s", name)
	}
	return body, err
}

func openArchiveFile(root *os.Root, name string) (*os.File, error) {
	if !fs.ValidPath(name) || name == "." || strings.ContainsRune(name, '\\') {
		return nil, fmt.Errorf("无效归档路径 %q", name)
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("归档条目需要普通文件 %s", name)
	}
	return root.Open(name)
}

func readCapture(ctx context.Context, root *os.Root, capture CaptureReport, stage string) (*capturedData, error) {
	project := &capturedData{
		responses: make(map[captureTask]capturedResponse), assets: make(map[string]string),
		issues: append([]Issue{}, capture.Issues...),
	}
	seen := map[string]bool{}
	for _, read := range capture.Reads {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		res := capturedResponse{read: read}
		for _, file := range read.Files {
			if !strings.HasPrefix(file.Path, "responses/") || seen[file.Path] {
				return nil, fmt.Errorf("响应文件路径重复或不属于 responses %q", file.Path)
			}
			seen[file.Path] = true
			body, err := readCaptureFile(root, file.Path, maxArchiveJSON)
			if err != nil {
				return nil, err
			}
			if !json.Valid(body) || len(body) != file.Bytes || fmt.Sprintf("%x", sha256.Sum256(body)) != file.SHA256 {
				return nil, fmt.Errorf("归档响应校验失败 %s", file.Path)
			}
			if stage != "" {
				path := filepath.Join(stage, "source", "notion", filepath.FromSlash(file.Path))
				if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					return nil, err
				}
				if err = writeAtomic(path, body); err != nil {
					return nil, err
				}
			}
			res.data = append(res.data, body)
		}
		key := captureTask{kind: read.Kind, id: read.ID, property: read.Property}
		if _, ok := project.responses[key]; ok {
			return nil, fmt.Errorf("采集清单包含重复读取 %s %s", read.Kind, read.ID)
		}
		project.responses[key] = res
		if !read.Complete {
			project.addIssue(read.ID, fmt.Sprintf("%s %s: %s", read.Kind, read.Property, read.Error))
		}
	}
	for _, asset := range capture.Attachments {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if asset.File == nil {
			if asset.SourceURL != "" {
				project.addIssue(asset.ID, "附件归档仅保留引用")
			}
			continue
		}
		file := *asset.File
		hash, err := hex.DecodeString(file.SHA256)
		if err != nil || len(hash) != sha256.Size || file.Path != "assets/"+file.SHA256 || file.Bytes < 0 || file.Bytes > maxAttachmentBytes {
			return nil, fmt.Errorf("无效附件清单 %s", asset.ID)
		}
		if !seen[file.Path] {
			if err := copyVerifiedAsset(root, stage, file); err != nil {
				return nil, err
			}
			seen[file.Path] = true
		}
		if prior := project.assets[asset.SourceURL]; prior != "" && prior != file.SHA256 {
			return nil, fmt.Errorf("同一附件引用出现不同的文件内容 %s", asset.ID)
		}
		project.assets[asset.SourceURL] = file.SHA256
	}
	return project, nil
}

func copyVerifiedAsset(root *os.Root, stage string, entry CaptureFile) error {
	input, err := openArchiveFile(root, entry.Path)
	if err != nil {
		return err
	}
	defer input.Close()
	var output io.Writer = io.Discard
	var file *os.File
	if stage != "" {
		dir := filepath.Join(stage, "assets")
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		file, err = os.OpenFile(filepath.Join(dir, entry.SHA256), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		output = file
	}
	hash := sha256.New()
	count, err := io.Copy(io.MultiWriter(output, hash), io.LimitReader(input, int64(entry.Bytes)+1))
	if file != nil {
		err = errors.Join(err, file.Sync(), file.Close())
	}
	if err != nil {
		return err
	}
	if count != int64(entry.Bytes) || entry.SHA256 != hex.EncodeToString(hash.Sum(nil)) {
		return fmt.Errorf("附件校验失败 %s", entry.Path)
	}
	return nil
}

func (c *capturedData) addIssue(id, message string) {
	c.issues = append(c.issues, Issue{SourceID: id, Message: message})
}
