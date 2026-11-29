package notion

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"

	"ownbase/internal/engine"
)

type AuditReport struct {
	Format            string                 `json:"format"`
	CaptureSHA256     string                 `json:"capture_sha256"`
	Scope             CaptureScope           `json:"scope"`
	CompletedReads    int                    `json:"completed_reads"`
	IncompleteReads   int                    `json:"incomplete_reads"`
	CoverageLimits    []string               `json:"coverage_limits"`
	SourceIssues      []Issue                `json:"source_issues"`
	Compatibility     []Compatibility        `json:"compatibility"`
	FormulaChecks     []FormulaCheck         `json:"formula_checks"`
	Projection        engine.ProjectionAudit `json:"projection"`
	ProjectionMatches bool                   `json:"projection_matches"`
	LosslessVerified  bool                   `json:"lossless_verified"`
}

type Compatibility struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	SourceType string `json:"source_type,omitempty"`
	Level      string `json:"level"`
}

func Audit(ctx context.Context, captureDir, workspace string) (AuditReport, error) {
	var report AuditReport
	root, err := os.OpenRoot(captureDir)
	if err != nil {
		return report, err
	}
	defer root.Close()
	body, capture, err := loadCaptureManifest(root)
	if err != nil {
		return report, err
	}
	data, err := readCapture(ctx, root, capture, "")
	if err != nil {
		return report, err
	}
	seed, err := projectCapture(ctx, data)
	if err != nil {
		return report, err
	}
	manifestHash := fmt.Sprintf("%x", sha256.Sum256(body))
	projection, err := engine.AuditNotion(ctx, workspace, seed, auditFiles(capture, manifestHash, len(body)))
	if err != nil {
		return report, err
	}
	checks, err := checkFormulas(ctx, seed)
	if err != nil {
		return report, err
	}
	report = AuditReport{
		Format: "ownbase.notion-audit.v1", CaptureSHA256: manifestHash, Scope: capture.Scope,
		CoverageLimits: append([]string{}, capture.CoverageLimits...),
		SourceIssues:   data.issues, Compatibility: compatibility(seed, capture), FormulaChecks: checks,
		Projection: projection, ProjectionMatches: len(projection.Differences) == 0,
	}
	for _, read := range capture.Reads {
		if read.Complete && len(read.Files) != 0 {
			report.CompletedReads++
		} else {
			report.IncompleteReads++
			if read.Complete {
				report.SourceIssues = append(report.SourceIssues, Issue{SourceID: read.ID, Message: "读取标为完成但没有响应文件 " + read.Kind})
			}
		}
	}
	return report, nil
}

func auditFiles(capture CaptureReport, manifestHash string, manifestSize int) []engine.BackupEntry {
	files := []engine.BackupEntry{{Path: "source/notion/report.json", SHA256: manifestHash, Bytes: int64(manifestSize)}}
	for _, read := range capture.Reads {
		for _, file := range read.Files {
			files = append(files, engine.BackupEntry{
				Path: "source/notion/" + file.Path, SHA256: file.SHA256, Bytes: int64(file.Bytes),
			})
		}
	}
	seen := map[string]bool{}
	for _, asset := range capture.Attachments {
		file := asset.File
		if file == nil || seen[file.Path] {
			continue
		}
		files = append(files, engine.BackupEntry{Path: file.Path, SHA256: file.SHA256, Bytes: int64(file.Bytes)})
		seen[file.Path] = true
	}
	return files
}

func compatibility(seed engine.NotionSeed, capture CaptureReport) []Compatibility {
	result := []Compatibility{}
	for _, field := range seed.Fields {
		level := "snapshot"
		if field.Kind == "relation" {
			level = "navigable_snapshot"
		}
		result = append(result, Compatibility{Kind: "field", ID: field.ID, SourceType: field.Config.NotionType, Level: level})
	}
	for _, note := range seed.Notes {
		level := "markdown"
		if note.ReadOnly {
			level = "partial_markdown"
		}
		result = append(result, Compatibility{Kind: "page", ID: note.ID, Level: level})
	}
	for _, object := range seed.Objects {
		if object.Kind == "view" || object.Kind == "database" || object.Kind == "template" {
			result = append(result, Compatibility{Kind: object.Kind, ID: object.ID, Level: "archived"})
		}
	}
	for _, asset := range capture.Attachments {
		level := "missing"
		if asset.File != nil {
			level = "bytes"
		} else if asset.Disposition == "external_reference" {
			level = "external_reference"
		}
		result = append(result, Compatibility{Kind: "attachment", ID: asset.ID, Level: level})
	}
	return result
}
