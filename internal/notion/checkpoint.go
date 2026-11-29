package notion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

type captureCheckpoint struct {
	report CaptureReport
	root   *os.Root
	data   *capturedData
}

// Resume writes a separate archive. Validated responses are replayed through
// the discovery logic so unvisited descendants and failed reads are scheduled.
func (c *Client) Resume(ctx context.Context, checkpoint, out string) (CaptureReport, error) {
	root, err := os.OpenRoot(checkpoint)
	if err != nil {
		return CaptureReport{}, err
	}
	defer root.Close()
	_, report, err := readCaptureManifest(root)
	if err != nil {
		return CaptureReport{}, err
	}
	if report.APIVersion != APIVersion {
		return CaptureReport{}, errors.New("续传需要匹配的 Notion API 版本")
	}
	data, err := readCapture(ctx, root, report, "")
	if err != nil {
		return CaptureReport{}, err
	}
	refresh := make(map[string]bool)
	for _, asset := range report.Attachments {
		if asset.File == nil && asset.Disposition != "external_reference" {
			for _, file := range asset.References {
				refresh[file] = true
			}
		}
	}
	for task, response := range data.responses {
		if !response.read.Complete || len(response.data) == 0 {
			delete(data.responses, task)
			continue
		}
		for _, file := range response.read.Files {
			if refresh[file.Path] {
				delete(data.responses, task)
				break
			}
		}
	}
	return c.capture(ctx, report.Scope, out, &captureCheckpoint{report: report, root: root, data: data})
}

func (r *captureRun) reuseAttachments(prior *captureCheckpoint) error {
	copied := map[string]bool{}
	for _, asset := range prior.report.Attachments {
		if asset.File == nil {
			continue
		}
		if !copied[asset.File.Path] {
			if err := copyVerifiedAsset(prior.root, r.out, *asset.File); err != nil {
				return err
			}
			copied[asset.File.Path] = true
		}
		asset.References = nil
		r.assets[asset.ID] = len(r.report.Attachments)
		r.report.Attachments = append(r.report.Attachments, asset)
	}
	return nil
}

func (r *captureRun) readTask(ctx context.Context, task captureTask, read *CaptureRead) error {
	response, ok := r.checkpoint[task]
	if !ok {
		return r.read(ctx, task, read)
	}
	r.replay, r.replaying = response.data, true
	defer func() {
		r.replay, r.replaying = nil, false
	}()
	if err := r.read(ctx, task, read); err != nil {
		return err
	}
	if len(r.replay) != 0 {
		return fmt.Errorf("续传包含多余的分页响应 %s %s", task.kind, task.id)
	}
	return nil
}

func (r *captureRun) request(ctx context.Context, method, path string, payload []byte) (json.RawMessage, error) {
	if !r.replaying {
		return r.client.request(ctx, method, path, payload)
	}
	if len(r.replay) == 0 {
		return nil, errors.New("续传缺少分页响应")
	}
	body := r.replay[0]
	r.replay = r.replay[1:]
	return body, nil
}
