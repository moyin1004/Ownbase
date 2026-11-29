package main

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"ownbase/internal/engine"
)

func backupWorkspace(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	workspace := flags.String("data", "./data", "要备份的工作区")
	output := flags.String("out", "", "备份 ZIP 路径")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *output == "" || flags.NArg() != 0 {
		return errors.New("请用 --out 指定备份文件路径")
	}
	manifest, err := engine.Backup(ctx, *workspace, *output)
	if err != nil {
		return err
	}
	fmt.Printf("已备份 %d 项到 %s。\n", len(manifest.Entries), *output)
	return nil
}

func restoreWorkspace(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	input := flags.String("backup", "", "备份 ZIP 路径")
	workspace := flags.String("data", "", "用于恢复的新工作区目录")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *input == "" || *workspace == "" || flags.NArg() != 0 {
		return errors.New("请用 --backup 指定备份，并用 --data 指定一个新工作区目录")
	}
	manifest, err := engine.Restore(ctx, *input, *workspace)
	if err != nil {
		return err
	}
	fmt.Printf("已校验 %d 项并恢复到 %s。\n", len(manifest.Entries), *workspace)
	return nil
}
