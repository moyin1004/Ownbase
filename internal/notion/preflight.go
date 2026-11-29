// Package notion contains read-only Notion acquisition adapters. Preflight
// deliberately inspects schemas only; it is not a full workspace export.
package notion

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const APIVersion = "2026-03-11"

var sourceID = regexp.MustCompile(`^[a-fA-F0-9]{32}$`)

type Client struct {
	token string
	base  string
	http  *http.Client
	wait  func(context.Context, time.Duration) error
}

func NewClient(token string) (*Client, error) {
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return nil, fmt.Errorf("请通过 NOTION_API_KEY 或 --token-file 配置本机 Notion Token；不要将 Token 写入命令参数")
	}
	return &Client{token: token, base: "https://api.notion.com", http: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return fmt.Errorf("Notion API 不允许重定向凭据") }}, wait: func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}}, nil
}

// DataSource only issues GET requests to a fixed Notion API origin.
func (c *Client) DataSource(ctx context.Context, id string) (json.RawMessage, error) {
	id = strings.ReplaceAll(strings.TrimPrefix(id, "collection://"), "-", "")
	if !sourceID.MatchString(id) {
		return nil, fmt.Errorf("数据源 ID 必须为 UUID")
	}
	body, err := c.request(ctx, http.MethodGet, "/v1/data_sources/"+id, nil)
	if err != nil {
		return nil, err
	}
	var object struct {
		Object     string                     `json:"object"`
		ID         string                     `json:"id"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err = json.Unmarshal(body, &object); err != nil {
		return nil, fmt.Errorf("Notion 响应不是有效 JSON")
	}
	if object.Object != "data_source" || strings.ReplaceAll(object.ID, "-", "") != strings.ToLower(id) || object.Properties == nil {
		return nil, fmt.Errorf("Notion 返回的对象与请求数据源不一致或缺少 schema")
	}
	return body, nil
}

func (c *Client) request(ctx context.Context, method, path string, payload []byte) (json.RawMessage, error) {
	for attempt := 0; attempt < 4; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Notion-Version", APIVersion)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.http.Do(req)
		if err != nil {
			if attempt < 3 && ctx.Err() == nil {
				if waitErr := c.wait(ctx, time.Second*time.Duration(1<<attempt)); waitErr != nil {
					return nil, waitErr
				}
				continue
			}
			return nil, fmt.Errorf("Notion 请求失败：%s", strings.ReplaceAll(err.Error(), c.token, "[REDACTED]"))
		}
		body, readErr := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
		res.Body.Close()
		if readErr != nil {
			if attempt < 3 && ctx.Err() == nil {
				if waitErr := c.wait(ctx, time.Second*time.Duration(1<<attempt)); waitErr != nil {
					return nil, waitErr
				}
				continue
			}
			return nil, readErr
		}
		if len(body) > 8<<20 {
			return nil, fmt.Errorf("Notion API 响应超过 8 MiB")
		}
		if res.StatusCode == 429 || res.StatusCode == 529 || res.StatusCode >= 500 {
			if attempt < 3 {
				delay := time.Second * time.Duration(1<<attempt)
				if retry, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && retry >= 0 {
					delay = time.Duration(retry) * time.Second
				}
				if err = c.wait(ctx, delay); err != nil {
					return nil, err
				}
				continue
			}
		}
		if res.StatusCode != http.StatusOK {
			var problem struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(body, &problem)
			return nil, fmt.Errorf("Notion HTTP %d (%s)", res.StatusCode, strings.ReplaceAll(problem.Code, c.token, "[REDACTED]"))
		}
		return body, nil
	}
	return nil, fmt.Errorf("Notion 重试次数耗尽")
}

type SourceSummary struct {
	ID                 string `json:"id"`
	Fields             int    `json:"fields"`
	Relations          int    `json:"relations"`
	Rollups            int    `json:"rollups"`
	Formulas           int    `json:"formulas"`
	FormulaDefinitions int    `json:"formula_definitions"`
	File               string `json:"file"`
	SHA256             string `json:"sha256"`
}

type Issue struct {
	SourceID string `json:"source_id"`
	Message  string `json:"message"`
}
type PreflightReport struct {
	Format           string          `json:"format"`
	APIVersion       string          `json:"api_version"`
	CapturedAt       string          `json:"captured_at"`
	Scope            string          `json:"scope"`
	LosslessVerified bool            `json:"lossless_verified"`
	Sources          []SourceSummary `json:"sources"`
	Issues           []Issue         `json:"issues"`
}

// Preflight archives complete data-source schemas (including available formula
// definitions). Records, bodies, views and attachments are explicitly out of scope.
func (c *Client) Preflight(ctx context.Context, ids []string, out string) (PreflightReport, error) {
	report := PreflightReport{Format: "ownbase.notion-preflight.v1", APIVersion: APIVersion, CapturedAt: time.Now().UTC().Format(time.RFC3339), Scope: "schemas_only", Sources: []SourceSummary{}, Issues: []Issue{}}
	if len(ids) == 0 {
		return report, fmt.Errorf("至少需要一个 --source 数据源 ID")
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		return report, err
	}
	for _, requested := range ids {
		body, err := c.DataSource(ctx, requested)
		if err != nil {
			report.Issues = append(report.Issues, Issue{SourceID: requested, Message: err.Error()})
			continue
		}
		var object struct {
			ID         string `json:"id"`
			Properties map[string]struct {
				Type    string `json:"type"`
				Formula struct {
					Expression string `json:"expression"`
				} `json:"formula"`
			} `json:"properties"`
		}
		if err = json.Unmarshal(body, &object); err != nil {
			return report, err
		}
		id := strings.ToLower(strings.ReplaceAll(object.ID, "-", ""))
		summary := SourceSummary{ID: object.ID, Fields: len(object.Properties), File: id + ".json"}
		for _, property := range object.Properties {
			switch property.Type {
			case "relation":
				summary.Relations++
			case "rollup":
				summary.Rollups++
			case "formula":
				summary.Formulas++
				if property.Formula.Expression != "" {
					summary.FormulaDefinitions++
				}
			}
		}
		// File URLs expire and contain temporary signing credentials. Preserve the
		// stable resource URL, not its signing parameters. The API token is redacted.
		data, err := c.archiveJSON(body)
		if err != nil {
			return report, err
		}
		sum := sha256.Sum256(data)
		summary.SHA256 = hex.EncodeToString(sum[:])
		if err = writeAtomic(filepath.Join(out, summary.File), data); err != nil {
			return report, err
		}
		report.Sources = append(report.Sources, summary)
		if summary.FormulaDefinitions != summary.Formulas {
			report.Issues = append(report.Issues, Issue{SourceID: object.ID, Message: "部分公式定义缺失；不能仅以计算快照判定兼容"})
		}
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return report, err
	}
	if err = writeAtomic(filepath.Join(out, "report.json"), append(data, '\n')); err != nil {
		return report, err
	}
	if len(report.Issues) > 0 {
		return report, fmt.Errorf("预检存在 %d 项问题，见本地 report.json", len(report.Issues))
	}
	return report, nil
}

// Preserve integer precision in the source payload, including fields the
// local data model does not recognize yet.
func (c *Client) archiveJSON(body json.RawMessage) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("Notion API 响应包含多余 JSON 数据")
	}
	data, err := json.MarshalIndent(redact(value, c.token), "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func redact(value any, token string) any {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			v[key] = redact(item, token)
		}
		return v
	case []any:
		for i, item := range v {
			v[i] = redact(item, token)
		}
		return v
	case string:
		v = strings.ReplaceAll(v, token, "[REDACTED]")
		if u, err := url.Parse(v); err == nil && (u.Scheme == "https" || u.Scheme == "http") {
			query := u.Query()
			signed := false
			for key := range query {
				lower := strings.ToLower(key)
				if strings.HasPrefix(lower, "x-amz-") || strings.HasPrefix(lower, "x-goog-") {
					signed = true
					query.Del(key)
				}
			}
			if signed {
				u.RawQuery = query.Encode()
				return u.String()
			}
		}
		return v
	}
	return value
}

func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".notion-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = io.Copy(f, bytes.NewReader(data)); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
