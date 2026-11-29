# Ownbase 数据格式与引擎设计

> 历史设计初稿。“SQLite 保存 Markdown 正文”和“计算字段仅保存快照”的首版范围已由 [完整实施方案](./implementation-plan.md) 替代。当前正文使用 Markdown 文件，数据库属性使用 SQLite；Notion 计算兼容需要独立验收。进度见 [实施进度](./progress.md)。

首版设计草案 · 2026-11-28

首版建议用 **SQLite 保存结构化数据和 Markdown 正文，用文件系统保存附件，用版本化 ZIP 做可移植备份**。数据库记录本身就是文档。进入数据库的文档有字段值和跨表关系，语雀笔记可以作为独立文档存在。两者共用正文、引用、附件和博客选稿能力。

## 运行时数据模型

```text
Database → DataSource → Field（字段定义）
                 └──→ Document（记录页，可含 Markdown 正文）
                         ├── FieldValue（字段值）
                         └── Relation → 目标 Document

Folder → Document（也可以是无数据源的独立笔记）
Document → 正文链接、附件引用、博客选稿
```

| 对象 | 建议存储 | 约束 |
| --- | --- | --- |
| 数据库与数据源 | `databases`、`data_sources` | 数据库是容器，每个数据源各有字段定义和记录。Notion 数据库可以包含多个数据源，导入时保留这层结构。[Notion 数据源](https://developers.notion.com/reference/data-source) |
| 文档与目录 | `documents`、`folders` | 文档统一保存 `id`、`title`、`body_md`，可关联数据源，位置由所属目录或父文档决定。有数据源的文档就是一条记录。标题属性读取 `documents.title`，编辑时也经由同一字段写入。 |
| 字段定义与字段值 | `fields`、`field_values` | 字段有稳定 ID、所属数据源、名称、类型、配置和列顺序。一条记录按字段 ID 保存值。新增和重命名字段都通过更新数据完成。 |
| 关系与正文链接 | `relation_edges`、`document_links` | Relation 存起点文档、字段、目标和顺序。正文链接单独记录。目标未导入时保留其来源标识，导入目标页后可补齐本地 ID。 |
| 来源与导入 | `sources`、`source_objects`、`import_runs` | 保存来源实例、源 ID 映射、可用的原始数据和导入问题。以 `(source_id, kind, external_key)` 唯一识别导入对象，字段的 `external_key` 包含来源数据源 ID。 |
| 附件 | `assets`、`document_assets`、本地文件 | 文件内容以 SHA-256 寻址。同一个文件可以被多个文档引用，各引用保留文件名等显示信息。 |
| 博客选稿 | `blog_posts`、`blog_post_assets` | 以文档 ID 选稿。公开标题、日期、URL 别名和附件授权单独保存，重导源文档时仍沿用这些设置。 |

本地 ID 使用 UUID，重导和恢复时保留原值。运行时以 `ownbase.db` 和 `assets/` 为一套数据目录。SQLite 表间使用外键，启动时对每个连接启用约束。事务内校验字段所属数据源，以及已解析的 Relation 目标是否属于字段配置允许的数据源。[SQLite 外键](https://www.sqlite.org/foreignkeys.html)

### 字段值和正文

- 普通属性的类型由 `fields.kind` 声明，`field_values.value_json` 保存按类型校验的 JSON 值。复选框用布尔值，单选和多选用选项 ID，日期用保留原精度的字符串或起止日期对象。显示名称由选项定义提供，选项改名时无需改写历史记录。首版用 SQLite 查询记录，等筛选和排序有明确需求后再为实际查询加入索引。
- 普通属性的 JSON `null` 表示来源明确给出了空值。导入时遗漏、读取失败或未授权的字段保留旧值并写入报告。Relation 的字段值行用 SQL `NULL` 标记其内容由边表承载，边表中无子项表示明确为空。只有确认关联数据源可读且分页完整时才替换整组边。Notion 的关系接口按页面 ID 返回目标，长关系列表需要分页。[Notion 页面属性](https://developers.notion.com/reference/page-property-values)
- Rollup 和 Formula 保存可取得的配置及计算结果，并记录 `captured_at`。计算结果带来源类型，保留可区分的空值与错误。首版把这些值展示为快照。未知字段、块或转换时降级的内容保留在备份中的来源快照里。
- 首版以 `body_md` 作为浏览和发布所用的正文。导入时保留能取得的 Notion 原始块，供未来改进转换。正文中的内部链接使用稳定 ID 对应的相对路径，例如同目录下的 `./<document-id>.md`。用户可解压备份，用普通 Markdown 工具直接打开。以后引入块编辑时，再通过显式迁移将正文写入权移交给块模型。

### 字段归属约束示例

下面是首版 SQLite 表结构的一个可运行片段。复合外键要求一条字段值所属的记录和字段定义来自同一个数据源。实际迁移还会补齐表中缺省的目录、选项、来源和关系等信息。

```sql
PRAGMA foreign_keys = ON;

CREATE TABLE data_sources (
    id TEXT PRIMARY KEY
) STRICT;

CREATE TABLE documents (
    id TEXT PRIMARY KEY,
    data_source_id TEXT REFERENCES data_sources(id),
    title TEXT NOT NULL,
    body_md TEXT NOT NULL DEFAULT '',
    UNIQUE (id, data_source_id)
) STRICT;

CREATE TABLE fields (
    id TEXT PRIMARY KEY,
    data_source_id TEXT NOT NULL REFERENCES data_sources(id),
    kind TEXT NOT NULL,
    name TEXT NOT NULL,
    UNIQUE (id, data_source_id)
) STRICT;

CREATE TABLE field_values (
    document_id TEXT NOT NULL,
    field_id TEXT NOT NULL,
    data_source_id TEXT NOT NULL,
    value_json TEXT CHECK (value_json IS NULL OR json_valid(value_json)),
    PRIMARY KEY (document_id, field_id),
    FOREIGN KEY (document_id, data_source_id) REFERENCES documents(id, data_source_id),
    FOREIGN KEY (field_id, data_source_id) REFERENCES fields(id, data_source_id)
) STRICT;
```

## 可移植备份格式

`ownbase-backup-v1.zip` 是私有备份包。解压后的文件为 UTF-8 文本或附件原文件。结构化对象用 NDJSON，每行是一个带 `type` 的 JSON 对象，便于流式读写。路径使用稳定 ID，显示名保留在元数据中。

```text
manifest.json                格式标识、格式版本、导出时间、文件路径和 SHA-256
data/sources.ndjson          来源实例及源 ID 映射
data/databases.ndjson        数据库、数据源、字段及选项定义
data/documents.ndjson        文档与目录元数据，正文通过 body_file 引用
data/field-values.ndjson     属性、计算快照及关系读取状态
data/references.ndjson       Relation、正文链接和附件引用
data/assets.ndjson           附件元数据与存放路径
data/blog-posts.ndjson       选稿、公开字段及附件授权
data/import-runs.ndjson      导入批次与问题记录
documents/<document-id>.md   可独立阅读的正文
assets/<sha256>              附件原始字节
source/<source-id>.ndjson    可取得的来源快照与版本信息
```

`manifest.json` 中使用固定格式名 `ownbase.backup` 和整数 `format_version`，与 SQLite 的内部迁移版本独立。对外发布清单及各类对象的 JSON Schema。清单列出除自身之外的载荷文件及校验值，指向本地对象的引用必须能在备份包内解析，保留出处的未解析外部关系仍可恢复。凭据、临时下载签名和运行缓存排除在备份之外。首版遇到高于所支持版本的备份时报告原因并保留源文件。[JSON Schema 2020-12](https://json-schema.org/draft/2020-12)

例如，`data/field-values.ndjson` 中的一行可以记录任务是否完成。下例用简写 ID，实际导出使用 UUID。

```json
{"type":"field_value","document_id":"task-1","field_id":"done-1","value":false}
```

博客导出已有独立的发布契约，输出 HTML 和带 YAML front matter 的 Markdown。发布构建输入只包含选稿与明确允许公开的数据，恢复包中的来源快照、导入报告和未选稿内容只在私有流程中读取。

## 引擎层边界

| 模块 | 职责 |
| --- | --- |
| 来源适配器 | 分别读取 Notion API、Notion 文件和语雀 Markdown。处理来源的分页、格式转换和错误，输出统一的文档、字段、引用和附件输入。通过引擎提交写入。 |
| 核心用例 | 提供导入、查询、备份、恢复、生成博客所需的业务操作。CLI 与本地 HTTP API 调用同一组用例，以 Ownbase ID 访问对象。 |
| 持久化 | 提供 SQLite 事务、表结构迁移和附件读写。存储层使用显式 SQL，负责主键、唯一键和外键约束。 |
| 备份与发布 | 备份从一致的数据快照生成并按版本恢复。发布从公开选稿生成稳定输出，预览和静态导出共用正文处理。 |

### 导入与备份的一致性

1. **导入和重试。** 上游读取和下载在事务外完成。附件写入临时文件、校验后移入 `assets/`。单条记录的正文、字段、关系、来源映射和导入进度一起提交。写入按批次串行，网络请求可以并行。断点续传时复用已有 ID，未完成的关系可在后续运行补齐。上游删除仅记为报告事件，本地数据可继续使用。
2. **快照。** 在同一读事务中导出结构化数据与其附件引用。附件内容按哈希不可变，导入中的暂存文件及仍被快照或构建引用的附件由延迟清理保护。输出完整校验通过后再交付备份文件。[SQLite 读写事务](https://www.sqlite.org/lang_transaction.html)
3. **恢复。** 检查包的版本、路径、重复条目、校验值和引用关系，向临时目录写入新数据库与附件。验证通过后交付到目标空目录。恢复保留文档、字段和选稿 ID，来源登录信息由用户重新配置。

## 首个技术样本

用两张 Notion 表「项目」「任务」和两篇语雀 Markdown 笔记验证设计。准备一个跨表 Relation、一个有明确空值的日期、一条缺少权限的引用、一项 Rollup 同源快照，以及两篇笔记共用的附件。依次验证重导不重复、字段改名后值仍可读取、缺权不会清空现有关系、空目录恢复后的 ID 和附件哈希一致。最后从两种来源各选一篇构建博客，核对站内链接以及私有引用是否正确处理。

验收时比较恢复前后的**逻辑内容**，包括文档、字段值、关系、附件、来源映射和选稿设置。SQLite 内部布局和导出时间允许不同。
