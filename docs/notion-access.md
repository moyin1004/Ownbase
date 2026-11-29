# 本机只读 Notion 接入

本地接入提供 schema 预检和数据采集两个命令。预检检查数据源权限、字段定义和公式源码。采集保存 API 给出的结构、正文块和可下载的 Notion 托管附件。两个命令均按只读权限运行。后续从采集目录导入 Ownbase 并核对行为，阶段定义见 [实施方案](./implementation-plan.md)。

## 本地配置

1. 在 Notion 为当前工作区选择或创建内部连接，仅授予此次读取所需的能力。不要授予新增、更新或删除内容权限。
2. 将需要迁移的页面/数据库显式连接到这个连接。用户现有的 MCP 连接和本地 API Token 是两个独立通道；MCP 能看到页面不代表新 Token 也能读取。
3. 在仓库根目录使用本机文本编辑器创建 `.notion-token`，内容只有 Token 一行。这个文件已被 Git 忽略，不要把 Token 发送到聊天或写进 docs。
4. 设置文件权限：

```sh
chmod 600 .notion-token
```

也可以通过 `NOTION_API_KEY` 环境变量运行命令。终端新设置的环境变量不会自动进入已经运行的桌面应用进程，因此需要由助手接续读取时，使用私密文件路径更直接。

参考：[Notion 连接能力](https://developers.notion.com/reference/capabilities)、[创建连接](https://developers.notion.com/docs/create-a-notion-integration)。

## 验证当前 Life OS 数据源

按 README 先构建应用。把下面的环境变量设置为该工作区中已授权的数据源 UUID。

```sh
./ownbase notion-preflight \
  --token-file .notion-token \
  --out ./data/notion-preflight \
  --source "$NOTION_PROJECTS_SOURCE_ID" \
  --source "$NOTION_TODO_SOURCE_ID" \
  --source "$NOTION_GOAL_OUTCOMES_SOURCE_ID" \
  --source "$NOTION_VALUE_GOALS_SOURCE_ID"
```

对应 Projects、Todo、Goal Outcomes、Value Goals。使用 API 版本 `2026-03-11`，只向固定 Notion API 地址发送 GET 请求；429/529/服务错误按返回的 Retry-After 或有界次数退避重试，终端中断可取消。不会在日志中打印 Token 或公式正文。

输出目录包含每个成功读取的数据源 JSON 和 `report.json`：

- 数据源 JSON 保存源字段 ID、类型、选项、关联/汇总配置及可取得的公式源码。临时文件签名参数不作为永久归档内容保存。
- 报告记录字段数量、公式数量、已取得源码的公式数量、读取失败和文件 SHA-256。
- 权限不足、对象不匹配、公式定义缺失时返回失败并保留问题报告，不将这些情况解释为正常空值。
- 报告始终标为 `schemas_only`、`lossless_verified: false`；预检成功不等于全量迁移成功。

当前四个数据源只是首批结构样本，后续还要递归盘点 Life OS 之外的入口、关联库、视图、模板、特殊块和附件。个人知识库迁移范围排除评论，集成无需开启评论权限。

## 采集真实数据

可从已发现的 Life OS 页面和四个数据源开始。配置好 Token 和对应页面权限，并将 `NOTION_LIFE_OS_PAGE_ID` 设为根页 UUID。

```sh
./ownbase notion-capture \
  --page "$NOTION_LIFE_OS_PAGE_ID" \
  --source "$NOTION_PROJECTS_SOURCE_ID" \
  --source "$NOTION_TODO_SOURCE_ID" \
  --source "$NOTION_GOAL_OUTCOMES_SOURCE_ID" \
  --source "$NOTION_VALUE_GOALS_SOURCE_ID"
```

命令会跟随子页面、数据库、关联目标和链接数据库视图。可用 `--database` 添加数据库入口，或用 `--discover` 添加连接可见的搜索结果。需要知道整个工作区的覆盖范围时，仍须根据工作区入口和授权范围核对。搜索和查询只会返回连接可见的对象。[搜索接口](https://developers.notion.com/reference/post-search) · [数据源查询](https://developers.notion.com/reference/query-a-data-source) · [视图列表](https://developers.notion.com/reference/list-views)

输出默认写入 `data/notion-captures/<时间戳>/`。使用 `--out` 时需给出新目录。若先前的读取中断，可以续传到新目录：

```sh
./ownbase notion-capture --resume ./data/notion-captures/PRIOR_CAPTURE --out ./data/notion-captures/NEXT_CAPTURE
```

续传沿用原范围，校验已有归档的响应和附件，复用已完成的读取并重新发现未采集的对象。失败的请求重新读取。归档保留较早的读取时间范围，中途发生的源端修改仍需核对。

| 输出 | 内容 |
| --- | --- |
| `responses/` | 页面、数据源、记录分页、递归块、分页属性、视图和模板响应。保留源 ID、未知字段、JSON 数字精度和列表次序。 |
| `assets/` | 已取得的 Notion 托管文件原始字节。按 SHA-256 寻址，报告同时记录引用和字节数。外链保留为引用，未下载的托管文件记录原因。 |
| `report.json` | 根对象范围、各读取链路状态、文件校验和以及覆盖限制。查询截断、游标异常、权限失败、观察到的页面编辑时间变化和文件读取失败均可定位。 |

托管文件需在签名有效期内下载。归档脱敏后的 URL 配合报告里的 SHA-256 定位原件。采集器当前识别已知 Notion S3 文件地址，每个文件上限 512 MiB。外部附件、废纸篓、权限、历史与自动化需要补充来源或单独核对。[Notion 文件对象](https://developers.notion.com/reference/file-object)

Notion 数据源查询每个查询最多返回 10,000 条。采集器发现 `request_status.type = incomplete` 会保留已取得的响应并返回失败，超大数据源还需按创建时间分片采集。[查询分页限制](https://developers.notion.com/reference/query-a-data-source#pagination-limit)

采集器报告固定写入 `lossless_verified: false`。归档的结构和文件还需导入目标工作区，对照字段、关系、计算结果和视图，并在空目录验证恢复。

## 当前就绪状态

本地模拟 API 测试已覆盖预检的权限、公式定义与限流重试，以及采集的分页、嵌套块、关系目标、视图详情、附件字节与 SHA-256、精度保留和失败报告。真实官方 API 已验证四个 Life OS 数据源可读，实际采集与验收见 [实施进度](./progress.md)。

## 离线导入 Ownbase

将下面的采集目录替换为 `notion-capture` 输出的实际目录。导入与浏览都可以离线运行。

```sh
./ownbase notion-import --capture ./data/notion-captures/CAPTURE_ID --data ./data/notion-workspace
./ownbase --data ./data/notion-workspace
```

导入校验清单、JSON 响应和附件字节，在同一磁盘上建好工作区再发布。首次导入使用新目录。同一采集清单再次指向已导入的工作区时，保留工作区中的本地修改。增量合并尚未实现。

每个已取得的页面生成一份 Markdown，数据库行、字段和可解析关联进入 SQLite。日期范围、状态组、人员、公式定义及结果保留为来源 JSON。导入界面可以打开已解析的关系记录和笔记中的本地链接，已取得的附件可离线打开。含有尚未支持的正文结构时，页面以只读方式显示。公式和汇总显示来源快照。

页面详情暂时取不到时，导入保留数据源查询已返回的记录与属性，并标记待补采。模板的定义和正文仍可归档，模板页不混入数据源的常规记录。

数据库可从视图选择器打开已捕获的 Notion 视图。预览使用现有表格，读取保存的列顺序、可见性、部分筛选和排序。相对日期、部分算式条件及日历、看板等原生布局仍待兼容。筛选条件无法应用时会显示原因。只缺少部分记录的筛选输入时，预览列出可判定的匹配结果与待核对的记录数。

导入后的 `import-report.json` 记录未完成的读取、未解析关系、仅保留快照的计算属性和正文兼容缺口。原始响应保存在 `source/notion/`，附件保存在工作区的 `assets/`。目前需要真实采集、视图与公式的行为对照，以及空目录备份恢复才能验收无损迁移。

## 核对采集归档

```sh
./ownbase notion-audit --capture ./data/notion-captures/CAPTURE_ID --data ./data/notion-workspace > ./data/notion-audit.json
```

按稳定 ID 对照字段、记录、类型化的来源与展示值、关系和归档对象。用 SHA-256 对照生成的 Markdown、附件及归档响应。核对期间应结束外部 Markdown 编辑。比较发现差异时，CLI 会输出 JSON 并以非零状态退出。对导入工作区和空目录恢复后的工作区都可运行同一命令。

`projection_matches` 表示本地工作区与采集包中的投影一致。报告还列出未完成读取、读取范围限制和各对象兼容级别。公式与汇总的快照和视图归档仍需另行验证交互行为。

`formula_checks` 用同一份采集归档中的输入逐行重算已支持的公式，并核对来源结果。报告单列输入缺失、语法未支持和依赖时钟的公式。公式引用的汇总仍使用来源快照，界面继续显示来源计算结果。

## 备份和离线恢复

使用导入后的工作区目录。备份期间请先退出该工作区的 Ownbase 进程，并结束外部 Markdown 编辑，以便一致地读取 SQLite 和文件。

```sh
./ownbase backup --data ./data/notion-workspace --out ./data/notion-workspace.zip
./ownbase restore --backup ./data/notion-workspace.zip --data ./data/notion-recovered
./ownbase --data ./data/notion-recovered
```

ZIP 包含版本清单、SQLite 业务表的逻辑 JSON、Markdown、附件、采集证据和导入报告。恢复会检查各文件的大小与 SHA-256，重新核对采集清单和记录引用，再重建数据库与搜索所需的本地索引。备份文件与恢复目录均使用新路径。来源工作区可以原样保留，用作恢复对照。备份会读取清单明确支持的数据目录和报告文件。

这一步验证本地数据能恢复。还需要将恢复后的真实工作区与 Notion 源数据逐项对照，核对源端采集范围和依赖行为。
