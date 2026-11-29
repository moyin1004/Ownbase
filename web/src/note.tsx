import { useState } from 'react';
import CodeMirror from '@uiw/react-codemirror';
import { markdown } from '@codemirror/lang-markdown';
import { Alert, App, Button, Card, Empty, Input, Popconfirm, Segmented, Space, Tag, Typography } from 'antd';
import { ArrowDownOutlined, ArrowUpOutlined, DeleteOutlined, PlusOutlined, SaveOutlined } from '@ant-design/icons';
import { api, errorMessage } from './types';
import type { Block, Note } from './types';

const extensions = [markdown()];
function serialize(blocks: Block[]) { return blocks.map(b => `<!-- block:${b.id} -->\n\n${b.markdown.replace(/\n+$/, '')}\n\n`).join(''); }

export function NoteEditor({ initial, setDirty, onSaved, openNote }: { initial: Note; setDirty: (value: boolean) => void; onSaved: (note: Note) => Promise<void>; openNote: (id: string) => void }) {
  const { message } = App.useApp();
  const [title, setTitle] = useState(initial.title);
  const [blocks, setBlocks] = useState(initial.blocks);
  const [body, setBody] = useState(initial.body);
  const [mode, setMode] = useState<'blocks' | 'source' | 'preview'>(initial.readOnly ? 'preview' : 'blocks');
  const [changed, setChanged] = useState(false);
  const [saving, setSaving] = useState(false);
  const change = () => { setChanged(true); setDirty(true); };
  const move = (index: number, delta: number) => { const copy = [...blocks]; [copy[index], copy[index + delta]] = [copy[index + delta], copy[index]]; setBlocks(copy); change(); };

  async function save() {
    setSaving(true);
    try {
      const saved = await api<Note>(`notes/${initial.id}`, 'PUT', { title, body: mode === 'blocks' ? serialize(blocks) : body, hash: initial.hash });
      setChanged(false); setDirty(false); await onSaved(saved); void message.success('已保存到 Markdown 文件');
    } catch (e) { void message.error(errorMessage(e)); } finally { setSaving(false); }
  }

  return <div className="note-editor">
    <Typography.Text type="secondary">NOTE · MARKDOWN</Typography.Text>
    <Input className="note-title" variant="borderless" aria-label="笔记标题" value={title} readOnly={initial.readOnly} onChange={e => { setTitle(e.target.value); change(); }} />
    <div className="toolbar"><Segmented value={mode} options={[...(initial.readOnly ? [] : [{ label: '块编辑', value: 'blocks' }]), { label: 'Markdown 源码', value: 'source' }, { label: '预览', value: 'preview' }]} onChange={value => { if (changed) { void message.info('请先保存修改再切换模式'); return; } setMode(value as typeof mode); }} /><Space>{changed && <Tag color="gold">未保存</Tag>}<Button type="primary" icon={<SaveOutlined />} loading={saving} disabled={initial.readOnly} onClick={() => void save()}>保存笔记</Button></Space></div>
    {initial.readOnly && <Alert className="page-alert" type="info" title="来源页面以只读方式显示" description="导入报告列出了需要核对的正文结构。" />}
    {mode === 'preview' ? <Card><article className="markdown-preview" dangerouslySetInnerHTML={{ __html: initial.html || '' }} onClick={e => { const link = (e.target as HTMLElement).closest('a'); if (!link) return; const local = /^\.\/([a-f0-9]{32})\.md$/.exec(link.getAttribute('href') || ''); if (local) { e.preventDefault(); openNote(local[1]); return; } link.target = '_blank'; link.rel = 'noreferrer'; }} /></Card> : mode === 'source' ? <Card><CodeMirror value={body} minHeight="460px" extensions={extensions} readOnly={initial.readOnly} onChange={value => { setBody(value); change(); }} aria-label="Markdown 正文" /></Card> : <>
      <Typography.Paragraph type="secondary">每页保存为一个 Markdown 文件。当前以顶层块编辑，列表和引用作为一个容器。</Typography.Paragraph>
      <Space orientation="vertical" className="block-list" size="middle">
        {!blocks.length && <Empty description="从第一个段落开始" />}
        {blocks.map((block, index) => <Card key={block.id} size="small" title={<Typography.Text type="secondary">{block.kind || '新段落'}</Typography.Text>} extra={<Space size={2}>
          <Button type="text" size="small" aria-label={`上移块 ${index + 1}`} icon={<ArrowUpOutlined />} disabled={index === 0} onClick={() => move(index, -1)} />
          <Button type="text" size="small" aria-label={`下移块 ${index + 1}`} icon={<ArrowDownOutlined />} disabled={index === blocks.length - 1} onClick={() => move(index, 1)} />
          <Popconfirm title="从笔记中移除这个块？" onConfirm={() => { setBlocks(blocks.filter(b => b.id !== block.id)); change(); }}><Button type="text" size="small" danger aria-label={`删除块 ${index + 1}`} icon={<DeleteOutlined />} /></Popconfirm>
        </Space>}><CodeMirror value={block.markdown} minHeight="64px" extensions={extensions} basicSetup={{ lineNumbers: false, foldGutter: false, highlightActiveLine: false }} onChange={value => { setBlocks(current => current.map(b => b.id === block.id ? { ...b, markdown: value } : b)); change(); }} aria-label={`块 ${index + 1}`} /></Card>)}
      </Space>
      <Button block type="dashed" icon={<PlusOutlined />} className="add-block" onClick={() => { setBlocks([...blocks, { id: crypto.randomUUID().replaceAll('-', ''), kind: 'Paragraph', markdown: '新段落' }]); change(); }}>添加块</Button>
    </>}
    {mode !== 'preview' && <Alert className="page-alert" type="info" title="Markdown 原本优先" description="当前没有将正文转换为其他编辑器的私有格式。Notion 特殊块的可视化编辑需通过迁移保真验证后接入。" />}
  </div>;
}
