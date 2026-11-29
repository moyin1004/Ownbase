package notion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
)

type listResponse struct {
	Object     string            `json:"object"`
	HasMore    *bool             `json:"has_more"`
	NextCursor *string           `json:"next_cursor"`
	Results    []json.RawMessage `json:"results"`
	Templates  []json.RawMessage `json:"templates"`
	Status     struct {
		Type   string `json:"type"`
		Reason string `json:"incomplete_reason"`
	} `json:"request_status"`
	PropertyItem struct {
		Rollup struct {
			Type string `json:"type"`
		} `json:"rollup"`
	} `json:"property_item"`
}

func (r *captureRun) list(ctx context.Context, read *CaptureRead, method, path string, parameters map[string]any, handle func(json.RawMessage) error) error {
	cursor := ""
	seen := map[string]bool{}
	seenObjects := map[string]bool{}
	var problems []error
	capped := false
	requireUniqueIDs := read.Kind != "property" && read.Kind != "search"
	for {
		endpoint, payload := listRequest(method, path, cursor, parameters)
		raw, err := r.request(ctx, method, endpoint, payload)
		if err != nil {
			return errors.Join(append(problems, err)...)
		}
		if err := r.save(ctx, read, raw); err != nil {
			return err
		}
		var page listResponse
		if err := json.Unmarshal(raw, &page); err != nil {
			return err
		}
		if read.Kind == "property" && page.Object == "property_item" && cursor == "" {
			read.Items = 1
			return handle(raw)
		}
		items := page.Results
		validEnvelope := page.Object == "list"
		if read.Kind == "templates" {
			items = page.Templates
			validEnvelope = page.Object == ""
		}
		if !validEnvelope || items == nil || page.HasMore == nil {
			return errors.New("API 响应缺少分页字段")
		}
		read.Items += len(items)
		for _, item := range items {
			if requireUniqueIDs {
				var object struct{ ID string }
				if err := json.Unmarshal(item, &object); err != nil || object.ID == "" {
					problems = append(problems, errors.New("分页结果缺少对象 ID"))
					continue
				}
				key := strings.ToLower(strings.ReplaceAll(object.ID, "-", ""))
				if seenObjects[key] {
					problems = append(problems, fmt.Errorf("分页返回重复对象 %s", key))
					continue
				}
				seenObjects[key] = true
			}
			if handle != nil {
				if err := handle(item); err != nil {
					problems = append(problems, err)
				}
			}
		}
		if page.Status.Type == "incomplete" && !capped {
			problems = append(problems, fmt.Errorf("Notion 标记查询结果不完整：%s", page.Status.Reason))
			capped = true
		}
		if !*page.HasMore {
			switch page.PropertyItem.Rollup.Type {
			case "incomplete", "unsupported":
				problems = append(problems, fmt.Errorf("Notion 未提供最终汇总值：%s", page.PropertyItem.Rollup.Type))
			}
			return errors.Join(problems...)
		}
		if page.NextCursor == nil || *page.NextCursor == "" || seen[*page.NextCursor] {
			return errors.Join(append(problems, errors.New("Notion 分页游标缺失或重复"))...)
		}
		cursor = *page.NextCursor
		seen[cursor] = true
	}
}

func listRequest(method, path, cursor string, parameters map[string]any) (string, []byte) {
	if method == http.MethodGet {
		query := url.Values{"page_size": {"100"}}
		for key, value := range parameters {
			query.Set(key, fmt.Sprint(value))
		}
		if cursor != "" {
			query.Set("start_cursor", cursor)
		}
		return path + "?" + query.Encode(), nil
	}
	body := map[string]any{"page_size": 100}
	maps.Copy(body, parameters)
	if cursor != "" {
		body["start_cursor"] = cursor
	}
	payload, _ := json.Marshal(body) // String/boolean/integer parameters only.
	return path, payload
}
