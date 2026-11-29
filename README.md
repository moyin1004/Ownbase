# Ownbase

本地优先的个人知识库：Markdown 笔记 + SQLite 数据库。当前以现有 Notion 的完整迁移为实施和验收目标。

- [完整实施方案](docs/implementation-plan.md)
- [实施进度](docs/progress.md)
- [本机只读 Notion 接入](docs/notion-access.md)
- [历史产品需求](docs/product-requirements.md)
- [历史数据引擎设计](docs/data-engine-design.md)

项目处于实现阶段，尚未完成真实 Notion 全量迁移与无损验收。

## 本地运行

需要 Go 1.24+ 和 Node.js 22.12+。当前工作区文件锁实现支持 macOS / Linux / FreeBSD；本轮实际验证环境为 macOS arm64。

```sh
cd web
npm ci
npm run build
cd ..
go build -o ownbase ./cmd/ownbase
./ownbase -data ./data -addr 127.0.0.1:8080
```

打开 [本地工作区](http://127.0.0.1:8080)。`make build` 可以依次完成前端和 Go 构建。前端使用 React、Ant Design 和 CodeMirror；构建产物由 Go 内嵌，运行时不需要 Node.js。

试用关联与计算示例（仅在空工作区添加示例，不使用真实 Notion 数据）：

```sh
./ownbase -data ./data/demo -demo
```

当前支持笔记、顶层 Markdown 块编辑、数据库表格、文本/数字/复选框/日期、正反向关联、基础汇总与本地公式。正文每页一个文件，位于 `notes/<页面ID>.md`；数据库业务数据保存在 `ownbase.db`。不得把整个数据库当作可删除缓存。

## 验证

```sh
cd web
npm run check
cd ..
go test ./...
go test -race ./...
go vet ./...
```

运行数据、前端构建产物和凭据文件不提交 Git；安装依赖后先构建前端，再构建可交付的 Go 二进制。Notion 真实迁移、计算兼容与备份恢复仍按进度表逐项验收。
