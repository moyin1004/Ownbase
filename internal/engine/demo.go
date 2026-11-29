package engine

import "fmt"

// SeedDemo is opt-in and refuses to add examples to an existing workspace.
func (e *Engine) SeedDemo() error {
	s, err := e.State()
	if err != nil {
		return err
	}
	if len(s.Collections) != 0 || len(s.Notes) != 0 {
		return nil
	}
	projects, err := e.CreateCollection("项目")
	if err != nil {
		return err
	}
	tasks, err := e.CreateCollection("任务")
	if err != nil {
		return err
	}
	budget, err := e.SaveField(Field{CollectionID: projects.ID, Name: "预算工时", Kind: "number"})
	if err != nil {
		return err
	}
	hours, err := e.SaveField(Field{CollectionID: tasks.ID, Name: "实际工时", Kind: "number"})
	if err != nil {
		return err
	}
	if _, err = e.SaveField(Field{CollectionID: tasks.ID, Name: "已完成", Kind: "checkbox"}); err != nil {
		return err
	}
	project, err := e.SaveField(Field{CollectionID: tasks.ID, Name: "所属项目", Kind: "relation", Config: FieldConfig{TargetCollectionID: projects.ID}})
	if err != nil {
		return err
	}
	taskRelation, err := e.SaveField(Field{CollectionID: projects.ID, Name: "关联任务", Kind: "relation", Config: FieldConfig{TargetCollectionID: tasks.ID, InverseFieldID: project.ID, Multiple: true}})
	if err != nil {
		return err
	}
	if _, err = e.SaveField(Field{CollectionID: projects.ID, Name: "已用工时", Kind: "rollup", Config: FieldConfig{RelationFieldID: taskRelation.ID, TargetFieldID: hours.ID, Aggregation: "sum"}}); err != nil {
		return err
	}
	if _, err = e.SaveField(Field{CollectionID: projects.ID, Name: "剩余工时", Kind: "formula", Config: FieldConfig{Expression: `prop("预算工时") - prop("已用工时")`}}); err != nil {
		return err
	}
	p, err := e.CreateRecord(projects.ID, "个人知识库")
	if err != nil {
		return err
	}
	if err = e.SetValue(p.ID, budget.ID, float64(100)); err != nil {
		return err
	}
	for i, title := range []string{"设计存储结构", "实现笔记编辑"} {
		r, err := e.CreateRecord(tasks.ID, title)
		if err != nil {
			return err
		}
		if err = e.SetValue(r.ID, hours.ID, float64(3+2*i)); err != nil {
			return err
		}
		if err = e.SetValue(r.ID, project.ID, []any{p.ID}); err != nil {
			return err
		}
	}
	n, err := e.CreateNote("个人知识库", "# 让知识留在自己手里\n\n正文保存在 Markdown，数据库属性保存在 SQLite。\n\n## 试试看\n\n在任务表修改实际工时，再回到项目表查看汇总与剩余工时。\n\n- 每篇笔记都可以独立打开\n- 每个顶层块都有稳定标识\n")
	if err != nil {
		return err
	}
	if err = e.SaveRecord(p.ID, p.Title, n.ID); err != nil {
		return err
	}
	fmt.Println("已创建示例：2 个任务工时为 3、5，项目已用 8，剩余 92。")
	return nil
}
