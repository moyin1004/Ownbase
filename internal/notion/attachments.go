package notion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const maxAttachmentBytes = 512 << 20

type Attachment struct {
	ID          string       `json:"id"`
	SourceURL   string       `json:"source_url,omitempty"`
	References  []string     `json:"response_files"`
	Disposition string       `json:"disposition"`
	File        *CaptureFile `json:"file,omitempty"`
	MediaType   string       `json:"media_type,omitempty"`
	Error       string       `json:"error,omitempty"`
}

func (r *captureRun) captureAttachments(ctx context.Context, raw json.RawMessage, responseFile string) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return // save already validated the response.
	}
	walkFileObjects(value, func(kind, locator string) {
		r.captureAttachment(ctx, kind, locator, responseFile)
	})
}

// Recognize explicit Notion file objects. Ordinary hyperlinks and mentions
// stay in the response and do not cause requests to unrelated sites.
func walkFileObjects(value any, found func(string, string)) {
	switch node := value.(type) {
	case map[string]any:
		for _, kind := range []string{"file", "file_upload", "external"} {
			details, ok := node[kind].(map[string]any)
			if !ok {
				continue
			}
			marker, _ := node["type"].(string)
			if marker != kind && details["expiry_time"] == nil {
				continue
			}
			key := "url"
			if kind == "file_upload" {
				key = "id"
			}
			locator, _ := details[key].(string)
			found(kind, locator)
		}
		for _, key := range sortedKeys(node) {
			walkFileObjects(node[key], found)
		}
	case []any:
		for _, child := range node {
			walkFileObjects(child, found)
		}
	}
}

func (r *captureRun) captureAttachment(ctx context.Context, kind, locator, responseFile string) {
	stable, ok := redact(locator, r.client.token).(string)
	if !ok {
		stable = locator
	}
	sum := sha256.Sum256([]byte(kind + ":" + stable))
	id := hex.EncodeToString(sum[:])
	index, exists := r.assets[id]
	if !exists {
		index = len(r.report.Attachments)
		r.assets[id] = index
		r.report.Attachments = append(r.report.Attachments, Attachment{
			ID: id, SourceURL: stable, Disposition: "missing",
		})
	}
	asset := &r.report.Attachments[index]
	if count := len(asset.References); count == 0 || asset.References[count-1] != responseFile {
		asset.References = append(asset.References, responseFile)
	}
	if asset.File != nil {
		return
	}
	switch {
	case locator == "":
		asset.Error = "文件对象缺少 URL 或上传 ID"
	case kind == "external":
		asset.Disposition = "external_reference"
	case kind == "file_upload":
		asset.Error = "API 仅返回上传 ID，需要补充文件原件"
	default:
		file, media, err := r.download(ctx, locator)
		if err != nil {
			asset.Error = err.Error()
			return
		}
		asset.File, asset.MediaType, asset.Disposition, asset.Error = &file, media, "captured", ""
	}
}

// Only use recognized Notion attachment buckets. The file request is separate
// from API authentication and redirects are blocked.
func notionFileURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" {
		return false
	}
	if u.Query().Get("X-Amz-Signature") == "" {
		return false
	}
	switch u.Hostname() {
	case "prod-files-secure.s3.us-west-2.amazonaws.com", "secure.notion-static.com.s3.us-west-2.amazonaws.com",
		"secure.notion-static.com.s3-us-west-2.amazonaws.com":
		return true
	case "s3.us-west-2.amazonaws.com", "s3-us-west-2.amazonaws.com":
		return strings.HasPrefix(u.EscapedPath(), "/secure.notion-static.com/") ||
			strings.HasPrefix(u.EscapedPath(), "/prod-files-secure/")
	default:
		return false
	}
}

func (r *captureRun) download(ctx context.Context, locator string) (CaptureFile, string, error) {
	if !notionFileURL(locator) {
		return CaptureFile{}, "", errors.New("文件下载地址不属于已验证的 Notion 文件存储")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, locator, nil)
	if err != nil {
		return CaptureFile{}, "", errors.New("Notion 文件下载地址格式无效")
	}
	request.Header.Set("Accept-Encoding", "identity")
	result, err := r.client.http.Do(request)
	if err != nil {
		// Transport errors include URLs. Do not put temporary signatures into reports.
		return CaptureFile{}, "", errors.New("Notion 文件下载失败")
	}
	defer result.Body.Close()
	if result.StatusCode != http.StatusOK {
		return CaptureFile{}, "", fmt.Errorf("Notion 文件下载 HTTP %d", result.StatusCode)
	}
	if result.ContentLength > maxAttachmentBytes {
		return CaptureFile{}, "", errors.New("附件超过本次采集支持的 512 MiB")
	}
	dir := filepath.Join(r.out, "assets")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return CaptureFile{}, "", err
	}
	file, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return CaptureFile{}, "", err
	}
	defer os.Remove(file.Name())
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(result.Body, maxAttachmentBytes+1))
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return CaptureFile{}, "", errors.New("附件写入未完成")
	}
	if size > maxAttachmentBytes || (result.ContentLength >= 0 && size != result.ContentLength) {
		return CaptureFile{}, "", errors.New("附件字节数超限或与响应长度不符")
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if err := os.Rename(file.Name(), filepath.Join(dir, digest)); err != nil {
		return CaptureFile{}, "", err
	}
	return CaptureFile{Path: "assets/" + digest, SHA256: digest, Bytes: int(size)}, result.Header.Get("Content-Type"), nil
}
