package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"gopkg.in/yaml.v3"
)

var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
var markerPattern = regexp.MustCompile(`^<!-- block:([a-f0-9]{32}) -->$`)

type Block struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Markdown string `json:"markdown"`
}

type Note struct {
	ReadOnly bool    `json:"readOnly,omitempty"`
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Hash     string  `json:"hash"`
	Body     string  `json:"body"`
	Blocks   []Block `json:"blocks"`
	HTML     string  `json:"html,omitempty"`
	metadata map[string]any
}

// Capture parser offsets instead of splitting on blank lines: fenced code,
// nested lists and quotes must remain valid Markdown when a block is moved.
type offsetParser struct {
	parser.BlockParser
	starts map[ast.Node]int
}

func (p *offsetParser) Open(parent ast.Node, r text.Reader, c parser.Context) (ast.Node, parser.State) {
	_, segment := r.Position()
	n, state := p.BlockParser.Open(parent, r, c)
	if n != nil {
		p.starts[n] = segment.Start
	}
	return n, state
}

type offsetTransformer struct {
	parser.ParagraphTransformer
	starts map[ast.Node]int
}

func (p *offsetTransformer) Transform(n *ast.Paragraph, r text.Reader, c parser.Context) {
	parent, previous := n.Parent(), n.PreviousSibling()
	start, ok := p.starts[n]
	p.ParagraphTransformer.Transform(n, r, c)
	if ok && n.Parent() == nil && parent != nil {
		replacement := parent.FirstChild()
		if previous != nil {
			replacement = previous.NextSibling()
		}
		if replacement != nil {
			p.starts[replacement] = start
		}
	}
}

func parseBlocks(body string) ([]Block, error) {
	return parseBlocksWithID(body, newID)
}

func parseBlocksWithID(body string, nextID func() string) ([]Block, error) {
	source := []byte(body)
	starts := map[ast.Node]int{}
	parsers := parser.DefaultBlockParsers()
	for i := range parsers {
		parsers[i] = util.Prioritized(&offsetParser{BlockParser: parsers[i].Value.(parser.BlockParser), starts: starts}, parsers[i].Priority)
	}
	transformers := parser.DefaultParagraphTransformers()
	for i := range transformers {
		transformers[i] = util.Prioritized(&offsetTransformer{ParagraphTransformer: transformers[i].Value.(parser.ParagraphTransformer), starts: starts}, transformers[i].Priority)
	}
	p := parser.NewParser(parser.WithBlockParsers(parsers...), parser.WithInlineParsers(parser.DefaultInlineParsers()...), parser.WithParagraphTransformers(transformers...))
	root := p.Parse(text.NewReader(source))
	type span struct {
		start int
		kind  string
	}
	spans := []span{}
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		start, ok := starts[n]
		if !ok {
			if n.Lines().Len() == 0 {
				return nil, fmt.Errorf("无法定位 Markdown 块")
			}
			start = n.Lines().At(0).Start
		}
		// Setext headings replace the preceding paragraph; their opening parser
		// runs on the underline rather than the first line of the heading.
		if n.Lines().Len() > 0 && n.Lines().At(0).Start < start {
			start = n.Lines().At(0).Start
		}
		for start > 0 && source[start-1] != '\n' {
			start--
		}
		spans = append(spans, span{start, n.Kind().String()})
	}
	blocks := []Block{}
	pending := ""
	seen := map[string]bool{}
	for i, span := range spans {
		end := len(source)
		if i+1 < len(spans) {
			end = spans[i+1].start
		}
		start := span.start
		if i == 0 {
			start = 0
		}
		content := strings.TrimRight(string(source[start:end]), "\r\n")
		if match := markerPattern.FindStringSubmatch(strings.TrimSpace(content)); span.kind == "HTMLBlock" && match != nil {
			if pending != "" {
				return nil, fmt.Errorf("连续的块标识没有内容")
			}
			pending = match[1]
			continue
		}
		if strings.TrimSpace(content) == "" {
			continue
		}
		id := pending
		pending = ""
		if id == "" {
			id = nextID()
		}
		if seen[id] {
			return nil, fmt.Errorf("重复块 ID: %s", id)
		}
		seen[id] = true
		blocks = append(blocks, Block{ID: id, Kind: span.kind, Markdown: content})
	}
	if pending != "" {
		return nil, fmt.Errorf("块标识后缺少内容")
	}
	// Definitions can be removed from Goldmark's AST. Retain definition-only input.
	if len(spans) == 0 && strings.TrimSpace(body) != "" {
		blocks = append(blocks, Block{ID: nextID(), Kind: "Markdown", Markdown: strings.TrimRight(body, "\r\n")})
	}
	return blocks, nil
}

func serializeBlocks(blocks []Block) string {
	var b strings.Builder
	for _, block := range blocks {
		fmt.Fprintf(&b, "<!-- block:%s -->\n\n%s\n\n", block.ID, strings.TrimRight(block.Markdown, "\r\n"))
	}
	return b.String()
}

func digest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func (e *Engine) notePath(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("无效笔记 ID")
	}
	return filepath.Join(e.root, "notes", id+".md"), nil
}

func (e *Engine) readNote(id string) (Note, error) {
	path, err := e.notePath(id)
	if err != nil {
		return Note{}, err
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return Note{}, ErrNotFound
	}
	if err != nil {
		return Note{}, err
	}
	if !info.Mode().IsRegular() {
		return Note{}, fmt.Errorf("笔记必须为普通文件")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Note{}, err
	}
	if len(data) > 4<<20 {
		return Note{}, fmt.Errorf("单篇笔记不能超过 4 MiB")
	}
	parts := bytes.SplitN(data, []byte("\n"), 2)
	if string(parts[0]) != "---" || len(parts) < 2 {
		return Note{}, fmt.Errorf("%s 缺少 YAML 元数据", id)
	}
	end := bytes.Index(parts[1], []byte("\n---\n"))
	if end < 0 {
		return Note{}, fmt.Errorf("%s 元数据未闭合", id)
	}
	meta := map[string]any{}
	if err = yaml.Unmarshal(parts[1][:end], &meta); err != nil {
		return Note{}, err
	}
	if meta["id"] != id {
		return Note{}, fmt.Errorf("笔记 ID 与文件名不一致: %s", id)
	}
	title, ok := meta["title"].(string)
	if !ok {
		return Note{}, fmt.Errorf("笔记标题需要字符串")
	}
	if err = validName(title); err != nil {
		return Note{}, err
	}
	body := string(parts[1][end+5:])
	blocks, err := parseBlocks(body)
	if err != nil {
		return Note{}, err
	}
	readOnly, _ := meta["notion_read_only"].(bool)
	n := Note{ID: id, ReadOnly: readOnly, Title: title, Hash: digest(data), Body: body, Blocks: blocks, metadata: meta}
	var rendered bytes.Buffer
	if err = goldmark.Convert([]byte(body), &rendered); err != nil {
		return Note{}, err
	}
	n.HTML = rendered.String()
	return n, nil
}

func atomicWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ownbase-*")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(temp, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (e *Engine) writeNote(n Note, expected string) (Note, error) {
	path, err := e.notePath(n.ID)
	if err != nil {
		return n, err
	}
	if expected != "" {
		existing, err := os.ReadFile(path)
		if err != nil {
			return n, err
		}
		if digest(existing) != expected {
			return n, ErrConflict
		}
	} else {
		if _, err = os.Lstat(path); err == nil {
			return n, ErrConflict
		} else if !os.IsNotExist(err) {
			return n, err
		}
	}
	data, err := encodeNote(n)
	if err != nil {
		return n, err
	}
	if err = atomicWrite(path, data); err != nil {
		return n, err
	}
	return e.readNote(n.ID)
}

func encodeNote(n Note) ([]byte, error) {
	if n.metadata == nil {
		n.metadata = map[string]any{}
	}
	n.metadata["id"] = n.ID
	n.metadata["title"] = n.Title
	meta, err := yaml.Marshal(n.metadata)
	if err != nil {
		return nil, err
	}
	data := append([]byte("---\n"), meta...)
	data = append(data, []byte("---\n")...)
	return append(data, serializeBlocks(n.Blocks)...), nil
}

func (e *Engine) listNotes() ([]Note, error) {
	entries, err := os.ReadDir(filepath.Join(e.root, "notes"))
	if err != nil {
		return nil, err
	}
	notes := []Note{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".md")
		n, err := e.readNote(id)
		if err != nil {
			return nil, err
		}
		notes = append(notes, n)
	}
	return notes, nil
}

func (e *Engine) reindex() error {
	notes, err := e.listNotes()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, n := range notes {
		for _, b := range n.Blocks {
			if seen[b.ID] {
				return fmt.Errorf("跨笔记重复块 ID: %s", b.ID)
			}
			seen[b.ID] = true
		}
	}
	for i, n := range notes {
		if serializeBlocks(n.Blocks) != n.Body {
			notes[i], err = e.writeNote(n, n.Hash)
			if err != nil {
				return err
			}
		}
	}
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM block_index; DELETE FROM note_index;"); err != nil {
		return err
	}
	for _, n := range notes {
		if _, err = tx.Exec("INSERT INTO note_index(id,title,hash) VALUES(?,?,?)", n.ID, n.Title, n.Hash); err != nil {
			return err
		}
		for i, b := range n.Blocks {
			if _, err = tx.Exec("INSERT INTO block_index(id,note_id,position,kind,text) VALUES(?,?,?,?,?)", b.ID, n.ID, i, b.Kind, b.Markdown); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (e *Engine) CreateNote(title, body string) (Note, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	title = strings.TrimSpace(title)
	if err := validName(title); err != nil {
		return Note{}, err
	}
	blocks, err := parseBlocks(body)
	if err != nil {
		return Note{}, err
	}
	// A new note always receives fresh block IDs, even when copied from another note.
	for i := range blocks {
		blocks[i].ID = newID()
	}
	n, err := e.writeNote(Note{ID: newID(), Title: title, Blocks: blocks}, "")
	if err != nil {
		return n, err
	}
	return n, e.reindex()
}

func (e *Engine) Note(id string) (Note, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.reindex(); err != nil {
		return Note{}, err
	}
	return e.readNote(id)
}

func (e *Engine) SaveNote(id, title, body, hash string) (Note, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	n, err := e.readNote(id)
	if err != nil {
		return n, err
	}
	if n.ReadOnly {
		return n, fmt.Errorf("此 Notion 页面含尚未支持编辑的来源结构")
	}
	if hash == "" || hash != n.Hash {
		return n, ErrConflict
	}
	if err = validName(strings.TrimSpace(title)); err != nil {
		return n, err
	}
	blocks, err := parseBlocks(body)
	if err != nil {
		return n, err
	}
	other, err := e.listNotes()
	if err != nil {
		return n, err
	}
	seen := map[string]bool{}
	for _, o := range other {
		if o.ID != id {
			for _, b := range o.Blocks {
				seen[b.ID] = true
			}
		}
	}
	for _, b := range blocks {
		if seen[b.ID] {
			return n, fmt.Errorf("块 ID 已属于另一篇笔记")
		}
	}
	n.Title = strings.TrimSpace(title)
	n.Blocks = blocks
	n, err = e.writeNote(n, hash)
	if err != nil {
		return n, err
	}
	return n, e.reindex()
}

// EditBlocks preserves all untouched IDs. A list/quote is one container block in v1.
func (e *Engine) EditBlocks(id, hash string, blocks []Block) (Note, error) {
	seen := map[string]bool{}
	for i := range blocks {
		b := &blocks[i]
		if b.ID == "" {
			b.ID = newID()
		}
		if !idPattern.MatchString(b.ID) || seen[b.ID] {
			return Note{}, fmt.Errorf("块 ID 无效或重复")
		}
		seen[b.ID] = true
		parsed, err := parseBlocks(b.Markdown)
		if err != nil {
			return Note{}, err
		}
		if len(parsed) != 1 {
			return Note{}, fmt.Errorf("每项应为一个顶层 Markdown 块")
		}
		b.Kind = parsed[0].Kind
	}
	n, err := e.Note(id)
	if err != nil {
		return n, err
	}
	return e.SaveNote(id, n.Title, serializeBlocks(blocks), hash)
}
