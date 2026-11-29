PRAGMA foreign_keys = ON;
PRAGMA journal_mode = WAL;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS schema_version(version INTEGER NOT NULL) STRICT;
INSERT INTO schema_version SELECT 1 WHERE NOT EXISTS(SELECT 1 FROM schema_version);

CREATE TABLE IF NOT EXISTS collections (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL
) STRICT;
CREATE TABLE IF NOT EXISTS fields (
 id TEXT PRIMARY KEY,
 collection_id TEXT NOT NULL REFERENCES collections(id),
 name TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('text','number','checkbox','date','relation','rollup','formula')),
 config TEXT NOT NULL CHECK(json_valid(config)),
 UNIQUE(collection_id,name),
 UNIQUE(id,collection_id)
) STRICT;
CREATE TABLE IF NOT EXISTS records (
 id TEXT PRIMARY KEY,
 collection_id TEXT NOT NULL REFERENCES collections(id),
 title TEXT NOT NULL,
 note_id TEXT UNIQUE,
 UNIQUE(id,collection_id)
) STRICT;
CREATE TABLE IF NOT EXISTS field_values (
 record_id TEXT NOT NULL,
 field_id TEXT NOT NULL,
 collection_id TEXT NOT NULL,
 value_json TEXT NOT NULL CHECK(json_valid(value_json)),
 PRIMARY KEY(record_id,field_id),
 FOREIGN KEY(record_id,collection_id) REFERENCES records(id,collection_id) ON DELETE CASCADE,
 FOREIGN KEY(field_id,collection_id) REFERENCES fields(id,collection_id) ON DELETE CASCADE
) STRICT;
CREATE TABLE IF NOT EXISTS relation_edges (
 field_id TEXT NOT NULL REFERENCES fields(id) ON DELETE CASCADE,
 source_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
 target_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
 position INTEGER NOT NULL,
 PRIMARY KEY(field_id,source_id,target_id)
) STRICT;
CREATE INDEX IF NOT EXISTS relation_reverse ON relation_edges(field_id,target_id);

-- Everything below is a rebuildable projection of Markdown files.
CREATE TABLE IF NOT EXISTS note_index (
 id TEXT PRIMARY KEY,
 title TEXT NOT NULL,
 hash TEXT NOT NULL
) STRICT;
CREATE TABLE IF NOT EXISTS block_index (
 id TEXT PRIMARY KEY,
 note_id TEXT NOT NULL REFERENCES note_index(id) ON DELETE CASCADE,
 position INTEGER NOT NULL,
 kind TEXT NOT NULL,
 text TEXT NOT NULL
) STRICT;

-- Notion source snapshots and display projections. Keep these separate from
-- editable field_values and never evaluate imported formulas as Ownbase code.
CREATE TABLE IF NOT EXISTS notion_objects (
 kind TEXT NOT NULL,
 id TEXT NOT NULL,
 source_json TEXT NOT NULL CHECK(json_valid(source_json)),
 PRIMARY KEY(kind,id)
) STRICT;
CREATE TABLE IF NOT EXISTS notion_cells (
 record_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
 field_id TEXT NOT NULL REFERENCES fields(id) ON DELETE CASCADE,
 status TEXT NOT NULL,
 message TEXT NOT NULL,
 source_json TEXT CHECK(source_json IS NULL OR json_valid(source_json)),
 display_json TEXT CHECK(display_json IS NULL OR json_valid(display_json)),
 PRIMARY KEY(record_id,field_id)
) STRICT;
