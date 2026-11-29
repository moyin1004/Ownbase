package engine

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func openTest(t *testing.T) *Engine {
	t.Helper()
	e, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}
func mustField(t *testing.T, e *Engine, f Field) Field {
	t.Helper()
	result, err := e.SaveField(f)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func mustCollection(t *testing.T, e *Engine, name string) Collection {
	t.Helper()
	c, err := e.CreateCollection(name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func mustRecord(t *testing.T, e *Engine, cid, title string) Record {
	t.Helper()
	r, err := e.CreateRecord(cid, title)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func set(t *testing.T, e *Engine, rid, fid string, v any) {
	t.Helper()
	if err := e.SetValue(rid, fid, v); err != nil {
		t.Fatal(err)
	}
}
func expectCell(t *testing.T, e *Engine, rid, fid string, want any) {
	t.Helper()
	s, err := e.State()
	if err != nil {
		t.Fatal(err)
	}
	got := s.Cells[rid][fid]
	if got.Error != "" || !reflect.DeepEqual(got.Value, want) {
		t.Fatalf("cell = %#v, want %#v", got, want)
	}
}

func TestRelationRollupFormulaLifecycle(t *testing.T) {
	e := openTest(t)
	projects := mustCollection(t, e, "项目")
	tasks := mustCollection(t, e, "任务")
	budget := mustField(t, e, Field{CollectionID: projects.ID, Name: "预算", Kind: "number"})
	hours := mustField(t, e, Field{CollectionID: tasks.ID, Name: "工时", Kind: "number"})
	project := mustField(t, e, Field{CollectionID: tasks.ID, Name: "所属项目", Kind: "relation", Config: FieldConfig{TargetCollectionID: projects.ID}})
	all := mustField(t, e, Field{CollectionID: projects.ID, Name: "任务", Kind: "relation", Config: FieldConfig{TargetCollectionID: tasks.ID, InverseFieldID: project.ID, Multiple: true}})
	used := mustField(t, e, Field{CollectionID: projects.ID, Name: "已用", Kind: "rollup", Config: FieldConfig{RelationFieldID: all.ID, TargetFieldID: hours.ID, Aggregation: "sum"}})
	remaining := mustField(t, e, Field{CollectionID: projects.ID, Name: "剩余", Kind: "formula", Config: FieldConfig{Expression: `prop("预算") - prop("已用")`}})
	p := mustRecord(t, e, projects.ID, "项目 P")
	a := mustRecord(t, e, tasks.ID, "任务 A")
	b := mustRecord(t, e, tasks.ID, "任务 B")
	set(t, e, p.ID, budget.ID, float64(100))
	set(t, e, a.ID, hours.ID, float64(3))
	set(t, e, b.ID, hours.ID, float64(5))
	set(t, e, a.ID, project.ID, []any{p.ID})
	set(t, e, b.ID, project.ID, []any{p.ID})
	expectCell(t, e, p.ID, used.ID, float64(8))
	expectCell(t, e, p.ID, remaining.ID, float64(92))
	set(t, e, b.ID, hours.ID, float64(7))
	expectCell(t, e, p.ID, remaining.ID, float64(90))
	budget.Name = "总预算"
	mustField(t, e, budget)
	expectCell(t, e, p.ID, remaining.ID, float64(90))
	s, err := e.State()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range s.Fields {
		if f.ID == remaining.ID && !strings.Contains(f.DisplayExpression, "总预算") {
			t.Fatal("formula display did not follow renamed field")
		}
	}
	if err = e.DeleteField(hours.ID); err == nil {
		t.Fatal("deleted a field still used by rollup")
	}
	if err = e.SetValue(p.ID, remaining.ID, float64(2)); err == nil {
		t.Fatal("computed field was editable")
	}
	if err = e.SetValue(p.ID, all.ID, []any{}); err == nil {
		t.Fatal("inverse relation was editable")
	}
	if err = e.SetValue(a.ID, project.ID, []any{b.ID}); err == nil {
		t.Fatal("accepted wrong target collection")
	}
	if err = e.DeleteRecord(b.ID); err != nil {
		t.Fatal(err)
	}
	expectCell(t, e, p.ID, used.ID, float64(3))
	expectCell(t, e, p.ID, remaining.ID, float64(97))
	set(t, e, a.ID, project.ID, []any{})
	expectCell(t, e, p.ID, used.ID, float64(0))
}

func TestFormulaSafetyNullsAndCycles(t *testing.T) {
	e := openTest(t)
	c := mustCollection(t, e, "公式")
	value := mustField(t, e, Field{CollectionID: c.ID, Name: "数字", Kind: "number"})
	r := mustRecord(t, e, c.ID, "测试")
	for name, test := range map[string]struct {
		expr string
		want any
	}{
		"lazy":           {`if(true, 7, 1 / 0)`, float64(7)},
		"null":           {`if(empty(prop("数字")), 0, prop("数字"))`, float64(0)},
		"quoted keyword": {`concat("if(x)", if(false, "no", "yes"))`, "if(x)yes"},
		"boolean":        {`false && (1 / 0 > 0)`, false},
		"round":          {`round(2.6) + abs(-2)`, float64(5)},
	} {
		t.Run(name, func(t *testing.T) {
			f := mustField(t, e, Field{CollectionID: c.ID, Name: name, Kind: "formula", Config: FieldConfig{Expression: test.expr}})
			expectCell(t, e, r.ID, f.ID, test.want)
		})
	}
	for i, expr := range []string{`os.Exit(1)`, `prop("missing")`, `1 + true`, `prop("数字").value`, `func() int { return 1 }()`, `prop("数字", 1)`} {
		if _, err := e.SaveField(Field{CollectionID: c.ID, Name: expr, Kind: "formula", Config: FieldConfig{Expression: expr}}); err == nil {
			t.Fatalf("accepted unsafe/invalid formula %d: %s", i, expr)
		}
	}
	a := mustField(t, e, Field{CollectionID: c.ID, Name: "A", Kind: "formula", Config: FieldConfig{Expression: `prop("数字") + 1`}})
	b := mustField(t, e, Field{CollectionID: c.ID, Name: "B", Kind: "formula", Config: FieldConfig{Expression: `prop("A") + 1`}})
	a.Config.Expression = `prop("B")`
	if _, err := e.SaveField(a); err == nil {
		t.Fatal("accepted dependency cycle")
	}
	set(t, e, r.ID, value.ID, float64(2))
	expectCell(t, e, r.ID, b.ID, float64(4))
	zero := mustField(t, e, Field{CollectionID: c.ID, Name: "除零", Kind: "formula", Config: FieldConfig{Expression: `1 / 0`}})
	s, err := e.State()
	if err != nil {
		t.Fatal(err)
	}
	if s.Cells[r.ID][zero.ID].Error == "" {
		t.Fatal("division by zero did not surface as error")
	}
	today := mustField(t, e, Field{CollectionID: c.ID, Name: "今天", Kind: "formula", Config: FieldConfig{Expression: `today()`}})
	snap, err := e.load()
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 11, 28, 23, 59, 0, 0, time.FixedZone("CST", 8*3600))
	ev := newEvaluator(snap, clock)
	if got := ev.cell(r.ID, today.ID); got.Value != "2026-11-28" || got.Error != "" {
		t.Fatal(got)
	}
}

func TestValueValidationAndForeignKeys(t *testing.T) {
	e := openTest(t)
	a := mustCollection(t, e, "A")
	b := mustCollection(t, e, "B")
	r := mustRecord(t, e, a.ID, "记录")
	for _, test := range []struct {
		kind string
		bad  any
	}{{"number", "2"}, {"checkbox", float64(1)}, {"date", "2026-02-30"}, {"text", true}} {
		f := mustField(t, e, Field{CollectionID: a.ID, Name: test.kind, Kind: test.kind})
		if err := e.SetValue(r.ID, f.ID, test.bad); err == nil {
			t.Fatalf("accepted invalid %s", test.kind)
		}
	}
	f := mustField(t, e, Field{CollectionID: b.ID, Name: "其他库", Kind: "number"})
	if err := e.SetValue(r.ID, f.ID, float64(1)); err == nil {
		t.Fatal("cross-collection value accepted")
	}
	if _, err := e.db.Exec("INSERT INTO field_values(record_id,field_id,collection_id,value_json) VALUES(?,?,?,?)", r.ID, f.ID, a.ID, "1"); err == nil {
		t.Fatal("SQL composite foreign key did not protect field ownership")
	}
	rel := mustField(t, e, Field{CollectionID: a.ID, Name: "自关联", Kind: "relation", Config: FieldConfig{TargetCollectionID: a.ID, Multiple: true}})
	set(t, e, r.ID, rel.ID, []any{r.ID})
	expectCell(t, e, r.ID, rel.ID, []string{r.ID})
}

func TestMarkdownBlockRoundTripAndConflict(t *testing.T) {
	e := openTest(t)
	literal := "<!-- block:" + strings.Repeat("a", 32) + " -->"
	body := "# 中文标题\n\n一段 **正文**。\n\n```markdown\n" + literal + "\n\n代码中的空行\n```\n\n- 列表一\n  - 嵌套列表\n- 列表二\n\n> 引用\n> 第二行\n"
	n, err := e.CreateNote("笔记", body)
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Blocks) != 5 {
		t.Fatalf("got %d blocks: %#v", len(n.Blocks), n.Blocks)
	}
	if !strings.Contains(n.Blocks[2].Markdown, literal) {
		t.Fatal("code fence marker was lost")
	}
	oldHash := n.Hash
	originalIDs := []string{}
	for _, b := range n.Blocks {
		originalIDs = append(originalIDs, b.ID)
	}
	n.Blocks[1].Markdown = "更新后的段落"
	n.Blocks[0], n.Blocks[1] = n.Blocks[1], n.Blocks[0]
	n, err = e.EditBlocks(n.ID, n.Hash, n.Blocks)
	if err != nil {
		t.Fatal(err)
	}
	if n.Blocks[0].ID != originalIDs[1] || n.Blocks[1].ID != originalIDs[0] {
		t.Fatal("moving blocks changed stable IDs")
	}
	if _, err = e.SaveNote(n.ID, n.Title, "覆盖", oldHash); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save = %v", err)
	}
	path, _ := e.notePath(n.ID)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = bytesReplaceFirst(data, []byte("title:"), []byte("custom: keep-me\ntitle:"))
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = e.SaveNote(n.ID, n.Title, n.Body, n.Hash); !errors.Is(err, ErrConflict) {
		t.Fatalf("external edit was overwritten: %v", err)
	}
	n, err = e.Note(n.ID)
	if err != nil {
		t.Fatal(err)
	}
	n, err = e.SaveNote(n.ID, "新标题", n.Body, n.Hash)
	if err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "custom: keep-me") {
		t.Fatal("unknown frontmatter was lost")
	}
	if _, err = e.Note("../../outside"); err == nil {
		t.Fatal("path traversal accepted")
	}
	dup := n.Blocks
	dup = append(dup, dup[0])
	if _, err = e.EditBlocks(n.ID, n.Hash, dup); err == nil {
		t.Fatal("duplicate block IDs accepted")
	}
}

func bytesReplaceFirst(data, old, next []byte) []byte {
	return []byte(strings.Replace(string(data), string(old), string(next), 1))
}

func TestMarkdownSpecialBlocks(t *testing.T) {
	for name, body := range map[string]string{"setext": "Paragraph\n\nTitle\n=====\n\nlast\n", "empty code": "# H\n\n```\n```\n\n---\n", "references": "[ref]: https://example.com\n\nA [link][ref].\n", "empty": ""} {
		t.Run(name, func(t *testing.T) {
			e := openTest(t)
			n, err := e.CreateNote(name, body)
			if err != nil {
				t.Fatal(err)
			}
			before := n.Body
			next, err := e.Note(n.ID)
			if err != nil {
				t.Fatal(err)
			}
			if next.Body != before {
				t.Fatalf("unstable serialization:\n%s\nvs\n%s", before, next.Body)
			}
			if name == "setext" && (len(next.Blocks) != 3 || !strings.HasPrefix(next.Blocks[1].Markdown, "Title\n=====")) {
				t.Fatalf("setext heading boundaries wrong: %#v", next.Blocks)
			}
		})
	}
}

func TestRestartIndexRebuildAndWorkspaceLock(t *testing.T) {
	root := t.TempDir()
	e, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := Open(root); err == nil {
		other.Close()
		t.Fatal("two processes can open same workspace")
	}
	c := mustCollection(t, e, "重启")
	f := mustField(t, e, Field{CollectionID: c.ID, Name: "数字", Kind: "number"})
	r := mustRecord(t, e, c.ID, "记录")
	set(t, e, r.ID, f.ID, float64(42))
	n, err := e.CreateNote("正文", "## 标题\n\n正文\n")
	if err != nil {
		t.Fatal(err)
	}
	if err = e.SaveRecord(r.ID, r.Title, n.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = e.db.Exec("DELETE FROM block_index; DELETE FROM note_index;"); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	expectCell(t, e, r.ID, f.ID, float64(42))
	restored, err := e.Note(n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.Hash != n.Hash || !reflect.DeepEqual(restored.Blocks, n.Blocks) {
		t.Fatal("rebuild changed source note")
	}
	var count int
	if err = e.db.QueryRow("SELECT count(*) FROM block_index").Scan(&count); err != nil || count != 2 {
		t.Fatalf("block index count %d: %v", count, err)
	}
	if _, err = os.Stat(filepath.Join(root, "notes", n.ID+".md")); err != nil {
		t.Fatal(err)
	}
}
