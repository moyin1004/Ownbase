package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"time"

	"ownbase/internal/engine"
	"ownbase/internal/server"
)

func main() {
	commands := map[string]func(context.Context, []string) error{
		"notion-preflight": notionPreflight,
		"notion-capture":   notionCapture,
		"notion-import":    notionImport,
		"notion-audit":     notionAudit,
		"backup":           backupWorkspace,
		"restore":          restoreWorkspace,
	}
	if len(os.Args) > 1 {
		if command := commands[os.Args[1]]; command != nil {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			if err := command(ctx, os.Args[2:]); err != nil && !errors.Is(err, flag.ErrHelp) {
				log.Fatal(err)
			}
			return
		}
	}
	data := flag.String("data", "./data", "本地数据目录")
	addr := flag.String("addr", "127.0.0.1:8080", "本机监听地址")
	demo := flag.Bool("demo", false, "在空数据目录创建项目和任务示例")
	flag.Parse()
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		log.Fatal(err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		log.Fatal("监听地址必须是回环 IP，例如 127.0.0.1:8080")
	}
	e, err := engine.Open(*data)
	if err != nil {
		log.Fatal(err)
	}
	defer e.Close()
	if *demo {
		if err = e.SeedDemo(); err != nil {
			log.Fatal(err)
		}
	}
	srv := &http.Server{Addr: *addr, Handler: server.Handler(e), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	fmt.Printf("Ownbase 已启动：http://%s\n数据目录：%s\n", *addr, *data)
	if err = srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
