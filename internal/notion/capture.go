package notion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// CaptureScope describes explicitly selected roots. Discover additionally
// searches everything visible to the integration. It cannot enumerate objects
// the integration was never granted access to.
type CaptureScope struct {
	Discover  bool     `json:"discover"`
	Pages     []string `json:"pages,omitempty"`
	Databases []string `json:"databases,omitempty"`
	Sources   []string `json:"data_sources,omitempty"`
}

type CaptureFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

type CaptureRead struct {
	Kind     string        `json:"kind"`
	ID       string        `json:"id,omitempty"`
	Property string        `json:"property_id,omitempty"`
	Items    int           `json:"items"`
	Complete bool          `json:"complete"`
	Files    []CaptureFile `json:"files,omitempty"`
	Error    string        `json:"error,omitempty"`
}

type CaptureReport struct {
	Format           string        `json:"format"`
	APIVersion       string        `json:"api_version"`
	StartedAt        time.Time     `json:"started_at"`
	FinishedAt       time.Time     `json:"finished_at"`
	Scope            CaptureScope  `json:"scope"`
	Reads            []CaptureRead `json:"reads"`
	Issues           []Issue       `json:"issues"`
	Attachments      []Attachment  `json:"attachments"`
	CoverageLimits   []string      `json:"coverage_limits"`
	LosslessVerified bool          `json:"lossless_verified"`
}

type notionObject struct {
	Object      string                `json:"object"`
	ID          string                `json:"id"`
	Type        string                `json:"type"`
	HasChildren bool                  `json:"has_children"`
	LastEdited  string                `json:"last_edited_time"`
	DataSources []struct{ ID string } `json:"data_sources"`
	Parent      struct {
		DatabaseID   string `json:"database_id"`
		DataSourceID string `json:"data_source_id"`
	} `json:"parent"`
	Properties map[string]notionProperty `json:"properties"`
	LinkToPage struct {
		PageID     string `json:"page_id"`
		DatabaseID string `json:"database_id"`
	} `json:"link_to_page"`
}

type notionProperty struct {
	ID       string          `json:"id"`
	Type     string          `json:"type"`
	Relation json.RawMessage `json:"relation"`
	Formula  struct {
		Expression string `json:"expression"`
	} `json:"formula"`
}

type captureTask struct{ kind, id, property string }

type captureRun struct {
	client     *Client
	out        string
	report     CaptureReport
	tasks      []captureTask
	known      map[captureTask]bool
	assets     map[string]int
	revisions  map[string]string
	checkpoint map[captureTask]capturedResponse
	replay     []json.RawMessage
	replaying  bool
}

func normalizedID(id string) (string, error) {
	id = strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(id, "collection://"), "-", ""))
	if !sourceID.MatchString(id) {
		return "", fmt.Errorf("Notion 对象 ID 必须为 UUID")
	}
	return id, nil
}

func (r *captureRun) enqueue(kind, id string) {
	normalized, err := normalizedID(id)
	if err != nil {
		r.issue("", fmt.Sprintf("%s 对象缺少有效 UUID", kind))
		return
	}
	r.add(captureTask{kind: kind, id: normalized})
}

func (r *captureRun) add(task captureTask) {
	if !r.known[task] {
		r.known[task] = true
		r.tasks = append(r.tasks, task)
	}
}

func (r *captureRun) issue(id, message string) {
	r.report.Issues = append(r.report.Issues, Issue{SourceID: id, Message: message})
}

// Capture preserves API responses before local conversion. Each invocation
// creates a fresh directory so a retry cannot mix two snapshots or overwrite
// the user's previous archive. Successfully read pages survive a later error.
func (c *Client) Capture(ctx context.Context, scope CaptureScope, out string) (CaptureReport, error) {
	return c.capture(ctx, scope, out, nil)
}

func (c *Client) capture(ctx context.Context, scope CaptureScope, out string, prior *captureCheckpoint) (CaptureReport, error) {
	run := captureRun{
		client: c, out: out, known: make(map[captureTask]bool), assets: make(map[string]int),
		revisions: make(map[string]string),
		report: CaptureReport{
			Format: "ownbase.notion-capture.v1", APIVersion: APIVersion,
			StartedAt: time.Now().UTC(), Scope: scope,
			Reads: []CaptureRead{}, Issues: []Issue{}, Attachments: []Attachment{},
			CoverageLimits: []string{
				"只覆盖本连接可读取的对象，工作区授权范围需要独立核对",
				"评论不在迁移范围内，数据源查询排除废纸篓记录",
				"历史版本、权限配置、自动化和外部附件原件需另行核对",
				"各端点读取时间不同，需与来源重新核对更新",
			},
		},
	}
	for _, entry := range []struct {
		kind string
		ids  []string
	}{{"page", scope.Pages}, {"database", scope.Databases}, {"data_source", scope.Sources}} {
		for _, id := range entry.ids {
			if _, err := normalizedID(id); err != nil {
				return run.report, fmt.Errorf("--%s: %w", strings.ReplaceAll(entry.kind, "data_source", "source"), err)
			}
			run.enqueue(entry.kind, id)
		}
	}
	if scope.Discover {
		run.add(captureTask{kind: "search"})
	}
	if len(run.tasks) == 0 {
		return run.report, errors.New("请选择 --page、--database、--source 或 --discover")
	}
	if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
		return run.report, err
	}
	if err := os.Mkdir(out, 0700); err != nil {
		return run.report, fmt.Errorf("无法新建采集目录 %s: %w", out, err)
	}
	if prior != nil {
		run.checkpoint = prior.data.responses
		run.report.StartedAt = prior.report.StartedAt
		run.report.CoverageLimits = append(run.report.CoverageLimits, "采集从已校验归档续传，复用的请求保留原读取时间")
		if err := run.reuseAttachments(prior); err != nil {
			return run.report, err
		}
	}
	// Write the initial manifest before the first request. Abrupt termination
	// leaves an unfinished manifest and only atomically written payloads.
	if err := run.saveReport(); err != nil {
		return run.report, err
	}
	for len(run.tasks) > 0 {
		if err := ctx.Err(); err != nil {
			run.issue("", err.Error())
			break
		}
		task := run.tasks[0]
		run.tasks = run.tasks[1:]
		read := CaptureRead{Kind: task.kind, ID: task.id, Property: task.property}
		if err := run.readTask(ctx, task, &read); err != nil {
			read.Error = err.Error()
		} else {
			read.Complete = true
		}
		run.report.Reads = append(run.report.Reads, read)
		if len(run.report.Reads)%64 == 0 {
			if err := run.saveReport(); err != nil {
				return run.report, err
			}
		}
	}
	for _, asset := range run.report.Attachments {
		if len(asset.References) != 0 && asset.Error != "" {
			run.issue(asset.ID, asset.Error)
		}
	}
	run.report.Attachments = slices.DeleteFunc(run.report.Attachments, func(asset Attachment) bool {
		return len(asset.References) == 0
	})
	run.report.FinishedAt = time.Now().UTC()
	if err := run.saveReport(); err != nil {
		return run.report, err
	}
	failures := len(run.report.Issues)
	for _, read := range run.report.Reads {
		if !read.Complete {
			failures++
		}
	}
	if failures > 0 {
		return run.report, fmt.Errorf("Notion 采集记录了 %d 项读取或覆盖问题，详见 report.json", failures)
	}
	return run.report, nil
}

func (r *captureRun) saveReport() error {
	data, err := json.MarshalIndent(r.report, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(r.out, "report.json"), append(data, '\n'))
}

func (r *captureRun) save(ctx context.Context, read *CaptureRead, body json.RawMessage) error {
	data, err := r.client.archiveJSON(body)
	if err != nil {
		return err
	}
	// A property ID is URL-encoded opaque data, not a safe filename.
	key := read.ID
	if read.Property != "" {
		hash := sha256.Sum256([]byte(read.Property))
		key += "/" + hex.EncodeToString(hash[:])
	}
	dir := filepath.Join(r.out, "responses", read.Kind, filepath.FromSlash(key))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("%06d.json", len(read.Files)+1))
	if err := writeAtomic(path, data); err != nil {
		return err
	}
	relative, err := filepath.Rel(r.out, path)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	read.Files = append(read.Files, CaptureFile{Path: filepath.ToSlash(relative), SHA256: hex.EncodeToString(sum[:]), Bytes: len(data)})
	r.captureAttachments(ctx, body, filepath.ToSlash(relative))
	return nil
}

func (r *captureRun) read(ctx context.Context, task captureTask, read *CaptureRead) error {
	id := task.id
	switch task.kind {
	case "search":
		return r.list(ctx, read, http.MethodPost, "/v1/search", nil, r.discovered)
	case "rows", "archived_rows":
		status := "active"
		if task.kind == "archived_rows" {
			status = "archived"
		}
		parameters := map[string]any{"archive_status": status}
		return r.list(ctx, read, http.MethodPost, "/v1/data_sources/"+id+"/query", parameters, r.discovered)
	case "blocks":
		return r.list(ctx, read, http.MethodGet, "/v1/blocks/"+id+"/children", nil, r.block)
	case "views", "linked_views":
		key := "database_id"
		if task.kind == "linked_views" {
			key = "data_source_id"
		}
		return r.list(ctx, read, http.MethodGet, "/v1/views", map[string]any{key: id}, r.discovered)
	case "templates":
		return r.list(ctx, read, http.MethodGet, "/v1/data_sources/"+id+"/templates", nil, func(raw json.RawMessage) error {
			var template struct{ ID string }
			if err := json.Unmarshal(raw, &template); err != nil {
				return err
			}
			r.enqueue("page", template.ID)
			return nil
		})
	case "property":
		return r.list(ctx, read, http.MethodGet, "/v1/pages/"+id+"/properties/"+task.property, nil, func(raw json.RawMessage) error {
			return r.propertyItem(raw, id, task.property)
		})
	case "page", "database", "data_source", "view":
		return r.object(ctx, task, read)
	default:
		return fmt.Errorf("未知采集对象 %s", task.kind)
	}
}

func (r *captureRun) object(ctx context.Context, task captureTask, read *CaptureRead) error {
	paths := map[string]string{"page": "/v1/pages/", "database": "/v1/databases/", "data_source": "/v1/data_sources/", "view": "/v1/views/"}
	raw, err := r.request(ctx, http.MethodGet, paths[task.kind]+task.id, nil)
	if err != nil {
		return err
	}
	if err := r.save(ctx, read, raw); err != nil {
		return err
	}
	var obj notionObject
	if err := json.Unmarshal(raw, &obj); err != nil {
		return err
	}
	id, err := normalizedID(obj.ID)
	if err != nil || id != task.id || obj.Object != task.kind {
		return errors.New("返回对象与请求的 ID 或类型不符")
	}
	read.Items = 1
	switch task.kind {
	case "page":
		r.pageDependencies(id, obj)
	case "database":
		if obj.DataSources == nil {
			return errors.New("数据库响应缺少数据源清单")
		}
		for _, source := range obj.DataSources {
			r.enqueue("data_source", source.ID)
		}
		r.add(captureTask{kind: "views", id: id})
	case "data_source":
		if obj.Properties == nil {
			return errors.New("数据源响应缺少字段定义")
		}
		r.add(captureTask{kind: "rows", id: id})
		r.add(captureTask{kind: "archived_rows", id: id})
		r.add(captureTask{kind: "templates", id: id})
		r.add(captureTask{kind: "linked_views", id: id})
		if obj.Parent.DatabaseID != "" {
			r.enqueue("database", obj.Parent.DatabaseID)
		}
		for _, name := range sortedKeys(obj.Properties) {
			r.schemaProperty(id, obj.Properties[name])
		}
	}
	return nil
}

func (r *captureRun) pageDependencies(id string, page notionObject) {
	r.observePageRevision(page)
	r.add(captureTask{kind: "blocks", id: id})
	for _, name := range sortedKeys(page.Properties) {
		r.pageProperty(id, page.Properties[name])
	}
	if page.Parent.DataSourceID != "" {
		r.enqueue("data_source", page.Parent.DataSourceID)
	}
}

func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (r *captureRun) schemaProperty(id string, prop notionProperty) {
	if prop.Type == "formula" && prop.Formula.Expression == "" {
		r.issue(id, fmt.Sprintf("公式字段 %s 缺少定义", prop.ID))
	}
	if prop.Type == "relation" {
		var target struct {
			DataSourceID string `json:"data_source_id"`
			DatabaseID   string `json:"database_id"`
		}
		if json.Unmarshal(prop.Relation, &target) != nil {
			r.issue(id, fmt.Sprintf("关联字段 %s 缺少目标定义", prop.ID))
		} else if target.DataSourceID != "" {
			r.enqueue("data_source", target.DataSourceID)
		} else if target.DatabaseID != "" {
			r.enqueue("database", target.DatabaseID)
		} else {
			r.issue(id, fmt.Sprintf("关联字段 %s 的目标可能未授权", prop.ID))
		}
	}
}

func (r *captureRun) pageProperty(id string, prop notionProperty) {
	switch prop.Type {
	case "title", "rich_text", "people", "relation", "rollup", "formula":
		decoded, err := url.PathUnescape(prop.ID)
		if err != nil || decoded == "" || decoded == "." || decoded == ".." {
			r.issue(id, "页面属性缺少有效字段 ID")
			return
		}
		r.add(captureTask{kind: "property", id: id, property: url.PathEscape(decoded)})
	}
}

func (r *captureRun) propertyItem(raw json.RawMessage, pageID, propertyID string) error {
	var item struct {
		Object   string               `json:"object"`
		Type     string               `json:"type"`
		Relation *struct{ ID string } `json:"relation"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return err
	}
	if item.Object != "property_item" || item.Type == "" {
		return errors.New("返回对象不是有效的页面属性")
	}
	if item.Type == "relation" {
		if item.Relation == nil || item.Relation.ID == "" {
			r.issue(pageID, fmt.Sprintf("关联属性 %s 缺少目标记录 ID", propertyID))
		} else {
			r.enqueue("page", item.Relation.ID)
		}
	}
	return nil
}

func (r *captureRun) discovered(raw json.RawMessage) error {
	var obj notionObject
	if err := json.Unmarshal(raw, &obj); err != nil {
		return err
	}
	switch obj.Object {
	case "page", "database", "data_source", "view":
		r.enqueue(obj.Object, obj.ID)
	default:
		return fmt.Errorf("遇到尚未识别的列表对象类型 %q", obj.Object)
	}
	if obj.Object == "page" {
		if id, err := normalizedID(obj.ID); err == nil {
			r.pageDependencies(id, obj)
		}
	}
	return nil
}

func (r *captureRun) observePageRevision(obj notionObject) {
	id, err := normalizedID(obj.ID)
	if err != nil || obj.LastEdited == "" {
		return
	}
	if previous, ok := r.revisions[id]; ok {
		if previous != "" && previous != obj.LastEdited {
			r.issue(id, "采集期间观察到页面编辑时间发生变化，需要重新核对对象与属性")
			// Keep just one issue per changed page.
			r.revisions[id] = ""
		}
		return
	}
	r.revisions[id] = obj.LastEdited
}

func (r *captureRun) block(raw json.RawMessage) error {
	var block notionObject
	if err := json.Unmarshal(raw, &block); err != nil {
		return err
	}
	if block.Object != "block" || block.Type == "" {
		return errors.New("返回对象不是有效的 Notion 块")
	}
	id, err := normalizedID(block.ID)
	if err != nil {
		return err
	}
	switch block.Type {
	case "child_page":
		r.enqueue("page", id)
	case "child_database":
		r.enqueue("database", id)
	default:
		if block.HasChildren {
			r.enqueue("blocks", id)
		}
	}
	if block.LinkToPage.PageID != "" {
		r.enqueue("page", block.LinkToPage.PageID)
	}
	if block.LinkToPage.DatabaseID != "" {
		r.enqueue("database", block.LinkToPage.DatabaseID)
	}
	if block.Type == "unsupported" {
		r.issue(id, "Notion API 返回 unsupported 块，原始内容需要补充来源")
	}
	return nil
}
