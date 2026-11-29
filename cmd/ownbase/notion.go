package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ownbase/internal/notion"
)

type sourcesFlag []string

func (s *sourcesFlag) String() string         { return strings.Join(*s, ",") }
func (s *sourcesFlag) Set(value string) error { *s = append(*s, value); return nil }

func notionPreflight(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("notion-preflight", flag.ContinueOnError)
	out := flags.String("out", "./data/notion-preflight", "本地 schema 与预检报告目录（不导入正文/记录）")
	tokenFile := flags.String("token-file", "", "只包含 Token 的本机私密文件；默认读取 NOTION_API_KEY 或 .notion-token")
	var sources sourcesFlag
	flags.Var(&sources, "source", "数据源 UUID，可重复指定")
	if err := flags.Parse(args); err != nil {
		return err
	}
	client, err := notionClient(*tokenFile)
	if err != nil {
		return err
	}
	report, err := client.Preflight(ctx, sources, *out)
	fmt.Printf("Notion schema 预检读取 %d 个数据源，发现 %d 项问题。报告位于 %s。\n", len(report.Sources), len(report.Issues), *out)
	return err
}

func notionCapture(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("notion-capture", flag.ContinueOnError)
	defaultOut := filepath.Join("data", "notion-captures", time.Now().UTC().Format("20060102T150405.000000000Z"))
	out := flags.String("out", defaultOut, "采集输出目录，需要使用新目录")
	resume := flags.String("resume", "", "复用已有采集目录中已完成并通过校验的响应")
	tokenFile := flags.String("token-file", "", "本机私密 Token 文件，默认读取 NOTION_API_KEY 或 .notion-token")
	discover := flags.Bool("discover", false, "同时采集连接可见的搜索结果")
	var pages, databases, sources sourcesFlag
	flags.Var(&pages, "page", "根页面 UUID，可重复")
	flags.Var(&databases, "database", "数据库 UUID，可重复")
	flags.Var(&sources, "source", "数据源 UUID，可重复")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("请用 --page、--database 或 --source 指定 UUID")
	}
	if *resume != "" && (*discover || len(pages)+len(databases)+len(sources) > 0) {
		return errors.New("续传沿用原采集范围，请单独指定 --resume")
	}
	client, err := notionClient(*tokenFile)
	if err != nil {
		return err
	}
	var report notion.CaptureReport
	if *resume != "" {
		report, err = client.Resume(ctx, *resume, *out)
	} else {
		report, err = client.Capture(ctx, notion.CaptureScope{
			Discover: *discover, Pages: pages, Databases: databases, Sources: sources,
		}, *out)
	}
	if !report.FinishedAt.IsZero() {
		fmt.Printf("Notion 采集记录 %d 条读取链路和 %d 个附件引用。报告位于 %s。\n", len(report.Reads), len(report.Attachments), filepath.Join(*out, "report.json"))
	}
	return err
}

func notionClient(tokenFile string) (*notion.Client, error) {
	token := os.Getenv("NOTION_API_KEY")
	if tokenFile == "" && strings.TrimSpace(token) == "" {
		if _, err := os.Stat(".notion-token"); !os.IsNotExist(err) {
			tokenFile = ".notion-token"
		}
	}
	if tokenFile != "" {
		info, err := os.Stat(tokenFile)
		if err != nil {
			return nil, fmt.Errorf("无法读取 Token 文件: %w", err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
			return nil, errors.New("Token 文件须为权限 600 的普通文件且不超过 4 KiB")
		}
		file, err := os.Open(tokenFile)
		if err != nil {
			return nil, fmt.Errorf("无法打开 Token 文件: %w", err)
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, 4097))
		if err != nil {
			return nil, err
		}
		if len(data) > 4096 {
			return nil, errors.New("Token 文件超过 4 KiB")
		}
		token = string(data)
	}
	return notion.NewClient(token)
}

func notionImport(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("notion-import", flag.ContinueOnError)
	capture := flags.String("capture", "", "notion-capture 生成的目录")
	destination := flags.String("data", "", "导入后生成的本地工作区目录")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *capture == "" || *destination == "" || flags.NArg() != 0 {
		return errors.New("请指定 --capture 和 --data")
	}
	report, err := notion.Import(ctx, *capture, *destination)
	if err != nil {
		return err
	}
	if report.Reused {
		fmt.Println("同一采集包已导入，保留现有工作区")
	}
	fmt.Printf("本地工作区包含 %d 篇笔记、%d 个数据源、%d 条记录及 %d 条关联。%d 项差异见 %s。\n",
		report.Notes, report.Collections, report.Records, report.Relations, len(report.Issues),
		filepath.Join(*destination, "import-report.json"))
	return nil
}

func notionAudit(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("notion-audit", flag.ContinueOnError)
	capture := flags.String("capture", "", "notion-capture 生成的目录")
	workspace := flags.String("data", "", "用于核对的导入或恢复工作区")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *capture == "" || *workspace == "" || flags.NArg() != 0 {
		return errors.New("请指定 --capture 和 --data")
	}
	report, err := notion.Audit(ctx, *capture, *workspace)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return err
	}
	if !report.ProjectionMatches {
		return fmt.Errorf("本地数据与采集投影存在 %d 项差异", len(report.Projection.Differences))
	}
	return nil
}
