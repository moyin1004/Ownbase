package notion

import (
	"encoding/json"
	"net/url"
	"path"
	"strings"

	"ownbase/internal/engine"
)

type richSpan struct {
	Type  string `json:"type"`
	Text  string `json:"plain_text"`
	Href  string `json:"href"`
	Style struct {
		Bold          bool   `json:"bold"`
		Italic        bool   `json:"italic"`
		Code          bool   `json:"code"`
		Strikethrough bool   `json:"strikethrough"`
		Underline     bool   `json:"underline"`
		Color         string `json:"color"`
	} `json:"annotations"`
}

func plainText(spans []richSpan) string {
	var result strings.Builder
	for _, span := range spans {
		result.WriteString(span.Text)
	}
	return result.String()
}

func markdownText(value string) string {
	var result strings.Builder
	for _, char := range value {
		if strings.ContainsRune("\\`*_{}[]()#+-.!|<>~&", char) {
			result.WriteByte('\\')
		}
		result.WriteRune(char)
	}
	return result.String()
}

type noteProjection struct {
	data        *capturedData
	pages       map[string]sourceObject
	stack       map[string]bool
	seen        map[string]bool
	pageID      string
	unsupported bool
}

func (c *capturedData) projectNote(id, title, sourceURL string, pages map[string]sourceObject) engine.ImportedNote {
	projection := noteProjection{
		data: c, pageID: id, pages: pages, stack: make(map[string]bool), seen: make(map[string]bool),
	}
	blocks := projection.blocks(id)
	return engine.ImportedNote{
		Note: engine.Note{ID: id, Title: title, Blocks: blocks}, SourceURL: sourceURL, ReadOnly: projection.unsupported,
	}
}

func (p *noteProjection) gap(message string) {
	p.unsupported = true
	p.data.addIssue(p.pageID, message)
}

func (p *noteProjection) blocks(parent string) []engine.Block {
	if p.stack[parent] {
		p.gap("正文块引用成环 " + parent)
		return nil
	}
	if len(p.stack) >= 128 {
		p.gap("正文块深度超过本地投影上限 " + parent)
		return nil
	}
	p.stack[parent] = true
	defer delete(p.stack, parent)

	response, ok := p.data.responses[captureTask{kind: "blocks", id: parent}]
	if !ok || !response.read.Complete {
		p.gap("正文块读取未完成 " + parent)
	}
	var blocks []engine.Block
	for _, raw := range response.data {
		var list listResponse
		if json.Unmarshal(raw, &list) != nil || list.Object != "list" {
			p.gap("正文块响应格式无法识别 " + parent)
			continue
		}
		for _, rawBlock := range list.Results {
			if block, ok := p.block(rawBlock); ok {
				blocks = append(blocks, block)
			}
		}
	}
	return blocks
}

func (p *noteProjection) block(raw json.RawMessage) (engine.Block, bool) {
	var object struct {
		ID, Object, Type string
		HasChildren      bool `json:"has_children"`
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || json.Unmarshal(raw, &keys) != nil || object.Object != "block" {
		p.gap("无法识别的正文块")
		return engine.Block{}, false
	}
	id, err := normalizedID(object.ID)
	if err != nil {
		p.gap("正文块缺少稳定 ID")
		return engine.Block{}, false
	}
	if p.seen[id] {
		p.gap("正文包含重复块 ID " + id)
		return engine.Block{}, false
	}
	p.seen[id] = true
	var body struct {
		RichText []richSpan `json:"rich_text"`
		Caption  []richSpan `json:"caption"`
		Title    string     `json:"title"`
		Language string     `json:"language"`
		Color    string     `json:"color"`
		Checked  bool       `json:"checked"`
		Toggle   bool       `json:"is_toggleable"`
		PageID   string     `json:"page_id"`
		Database string     `json:"database_id"`
		URL      string     `json:"url"`
		Name     string     `json:"name"`
		Type     string     `json:"type"`
		File     struct{ URL string }
		External struct{ URL string }
	}
	if len(keys[object.Type]) > 0 && json.Unmarshal(keys[object.Type], &body) != nil {
		p.gap("无法解析正文块 " + id)
	}
	text := p.richMarkdown(body.RichText, id)
	if (body.Color != "" && body.Color != "default") || body.Toggle {
		p.gap("块颜色或折叠设置已归档 " + id)
	}
	switch object.Type {
	case "paragraph":
	case "heading_1", "heading_2", "heading_3":
		heading := map[string]string{"heading_1": "# ", "heading_2": "## ", "heading_3": "### "}
		text = heading[object.Type] + text
	case "bulleted_list_item":
		text = "- " + indentLines(text, "  ")
	case "numbered_list_item":
		text = "1. " + indentLines(text, "   ")
		p.gap("编号列表的连续编号需核对 " + id)
	case "to_do":
		box := "- [ ] "
		if body.Checked {
			box = "- [x] "
		}
		text = box + indentLines(text, "  ")
	case "quote":
		text = "> " + indentLines(text, "> ")
	case "code":
		code := plainText(body.RichText)
		fence := "```"
		for strings.Contains(code, fence) {
			fence += "`"
		}
		lang := strings.ReplaceAll(strings.ToLower(body.Language), " ", "-")
		if strings.ContainsAny(lang, "\r\n`") {
			lang = ""
		}
		text = fence + lang + "\n" + code + "\n" + fence
		if len(body.Caption) > 0 {
			p.gap("代码块说明已归档 " + id)
		}
	case "divider":
		text = "---"
	case "child_page", "link_to_page":
		target := id
		if object.Type == "link_to_page" {
			target, _ = normalizedID(body.PageID)
		}
		if page, ok := p.pages[target]; ok {
			text = "[" + markdownText(p.data.pageTitle(target, page)) + "](./" + target + ".md)"
		} else {
			text = "页面引用 " + markdownText(displayTitle(body.Title, id))
			p.gap("页面链接目标尚未投影 " + id)
		}
	case "image", "file", "video", "audio", "pdf":
		label := displayTitle(plainText(body.Caption), displayTitle(body.Name, object.Type))
		locator := body.File.URL
		if body.Type == "external" {
			locator = body.External.URL
		}
		if hash := p.data.assets[locator]; hash != "" {
			text = "[" + markdownText(label) + "](../assets/" + hash + ")"
			if object.Type == "image" {
				text = "!" + text
			}
			if object.Type == "video" || object.Type == "audio" {
				p.gap("媒体文件已保存为下载链接 " + id)
			}
		} else {
			text = "附件 " + markdownText(label)
			if link := safeMarkdownURL(locator); link != "" {
				text = "[" + text + "](<" + link + ">)"
			}
			p.gap("附件缺少离线文件 " + id)
		}
	default:
		label := "Notion 块 " + markdownText(object.Type)
		if body.Title != "" {
			label += " " + markdownText(body.Title)
		}
		text = "> " + label + "\n> " + indentLines(text, "> ")
		p.gap("保留复杂块的来源结构 " + id + " (" + object.Type + ")")
	}
	if strings.TrimSpace(text) == "" {
		// A visible stable marker for an empty source paragraph.
		text = "&nbsp;"
	}
	if object.HasChildren && object.Type != "child_page" && object.Type != "child_database" {
		children := p.blocks(id)
		var nested []string
		for _, block := range children {
			nested = append(nested, block.Markdown)
		}
		// A single blockquote keeps the root id attached to the whole
		// projection. Child IDs remain available in the source block lists.
		text = "> " + indentLines(text+"\n\n"+strings.Join(nested, "\n\n"), "> ")
		p.gap("嵌套块已投影为只读段落，子块 ID 保留在归档 " + id)
	}
	return engine.Block{ID: id, Markdown: text}, true
}

func indentLines(text, prefix string) string {
	return strings.ReplaceAll(text, "\n", "\n"+prefix)
}

func (p *noteProjection) richMarkdown(spans []richSpan, id string) string {
	var out strings.Builder
	for _, span := range spans {
		if (span.Type != "" && span.Type != "text") || span.Style.Underline ||
			span.Style.Strikethrough || (span.Style.Color != "" && span.Style.Color != "default") {
			p.gap("富文本的部分格式或引用语义保存在归档 " + id)
		}
		value := markdownText(strings.ReplaceAll(span.Text, "\r", ""))
		if strings.Contains(value, "\n") {
			p.gap("富文本中的换行已投影为 Markdown 换行 " + id)
			value = strings.ReplaceAll(value, "\n", "  \n")
		}
		if span.Style.Code {
			ticks := "`"
			for strings.Contains(span.Text, ticks) {
				ticks += "`"
			}
			value = ticks + " " + strings.ReplaceAll(span.Text, "\n", " ") + " " + ticks
		}
		if span.Style.Bold && value != "" {
			value = "**" + value + "**"
		}
		if span.Style.Italic && value != "" {
			value = "*" + value + "*"
		}
		if link := p.link(span.Href, id); link != "" {
			value = "[" + value + "](<" + link + ">)"
		}
		out.WriteString(value)
	}
	return out.String()
}

func (p *noteProjection) link(raw, blockID string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		p.gap("链接无法解析 " + blockID)
		return ""
	}
	if strings.HasSuffix(u.Hostname(), ".notion.so") || u.Hostname() == "notion.so" || u.Hostname() == "app.notion.com" || strings.HasSuffix(u.Hostname(), ".notion.site") {
		slug := path.Base(u.Path)
		for _, length := range []int{36, 32} {
			if len(slug) >= length {
				id, err := normalizedID(slug[len(slug)-length:])
				if err == nil && p.pages[id].ID != "" && u.Fragment == "" {
					return "./" + id + ".md"
				}
			}
		}
		p.gap("链接的 Notion 页面或块锚点仍指向来源 " + blockID)
	}
	link := safeMarkdownURL(raw)
	if link == "" {
		p.gap("链接格式仅保存在归档 " + blockID)
	}
	return link
}

func safeMarkdownURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || strings.ContainsAny(raw, "\r\n<>") {
		return ""
	}
	if u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "mailto" {
		return ""
	}
	return u.String()
}
