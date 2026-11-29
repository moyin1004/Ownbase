import { useEffect, useState } from 'react';
import { Alert, App, Badge, Button, Card, Empty, Form, Input, Layout, Menu, Modal, Space, Spin, Typography } from 'antd';
import { BookOutlined, DatabaseOutlined, FileMarkdownOutlined, HomeOutlined, PlusOutlined, ReloadOutlined } from '@ant-design/icons';
import type { Collection, Note, Selection, State } from './types';
import { api, errorMessage } from './types';
import { DatabaseView } from './database';
import { NoteEditor } from './note';

export function Workspace() {
  const { message, modal } = App.useApp();
  const [state, setState] = useState<State>();
  const [selection, setSelection] = useState<Selection>({ type: 'home' });
  const [note, setNote] = useState<Note>();
  const [dirty, setDirty] = useState(false);
  const [error, setError] = useState('');
  const [creating, setCreating] = useState<'note' | 'collection'>();
  const [saving, setSaving] = useState(false);
  const [form] = Form.useForm<{ name: string }>();

  async function reload() { const next = await api<State>('state'); setState(next); setError(''); }
  useEffect(() => { void reload().catch(e => setError(errorMessage(e))); }, []);
  useEffect(() => { const handler = (e: BeforeUnloadEvent) => { if (dirty) { e.preventDefault(); e.returnValue = ''; } }; window.addEventListener('beforeunload', handler); return () => window.removeEventListener('beforeunload', handler); }, [dirty]);

  function navigate(next: Selection) {
    const perform = async () => {
      try { if (next.type === 'note') setNote(await api<Note>(`notes/${next.id}`)); setDirty(false); setSelection(next); }
      catch (e) { void message.error(errorMessage(e)); }
    };
    if (dirty) modal.confirm({ title: '放弃尚未保存的笔记修改？', okText: '放弃修改', cancelText: '继续编辑', onOk: perform });
    else void perform();
  }

  function create(type: 'note' | 'collection') {
    const perform = () => { form.resetFields(); setCreating(type); };
    if (dirty) modal.confirm({ title: '放弃尚未保存的笔记修改？', onOk: () => { setDirty(false); setSelection({ type: 'home' }); perform(); } });
    else perform();
  }

  async function submitCreate({ name }: { name: string }) {
    setSaving(true);
    try {
      if (creating === 'note') {
        const created = await api<Note>('notes', 'POST', { title: name, body: '' });
        setNote(created); setSelection({ type: 'note', id: created.id });
      } else {
        const created = await api<Collection>('collections', 'POST', { name });
        setSelection({ type: 'collection', id: created.id });
      }
      setCreating(undefined); await reload();
    } catch (e) { void message.error(errorMessage(e)); } finally { setSaving(false); }
  }

  const title = selection.type === 'collection' ? state?.collections.find(c => c.id === selection.id)?.name : selection.type === 'note' ? note?.title : '工作区';
  return <Layout className="workspace">
    <Layout.Sider width={236} theme="light" className="sidebar" breakpoint="lg" collapsedWidth={68}>
      <div className="brand"><BookOutlined /><span>Ownbase</span></div>
      <Typography.Text type="secondary" className="tagline">知识，留在自己手里。</Typography.Text>
      <Menu mode="inline" selectedKeys={[selection.type === 'home' ? 'home' : selection.id]} onClick={({ key }) => {
        if (key === 'new-collection') create('collection');
        else if (key === 'new-note') create('note');
        else if (key === 'home') navigate({ type: 'home' });
        else navigate({ type: state?.collections.some(c => c.id === key) ? 'collection' : 'note', id: key });
      }} items={[
        { key: 'home', icon: <HomeOutlined />, label: '工作区' },
        { type: 'group', label: '数据库', children: [...(state?.collections || []).map(c => ({ key: c.id, icon: <DatabaseOutlined />, label: c.name })), { key: 'new-collection', icon: <PlusOutlined />, label: '新建数据库' }] },
        { type: 'group', label: '笔记', children: [...(state?.notes || []).map(n => ({ key: n.id, icon: <FileMarkdownOutlined />, label: n.title })), { key: 'new-note', icon: <PlusOutlined />, label: '新建笔记' }] },
      ]} />
      <div className="local-status"><Badge status="success" text="本地工作区" /><br /><Typography.Text type="secondary">每页一个 Markdown</Typography.Text></div>
    </Layout.Sider>
    <Layout>
      <Layout.Header className="topbar"><Typography.Text type="secondary">个人知识库 / {title}</Typography.Text><Button icon={<ReloadOutlined />} onClick={async () => { if (dirty) { void message.info('请先保存当前笔记'); return; } try { await reload(); if (selection.type === 'note') setNote(await api<Note>(`notes/${selection.id}`)); } catch (e) { setError(errorMessage(e)); } }}>刷新</Button></Layout.Header>
      <Layout.Content className="content">
        {error && <Alert type="error" showIcon title={error} className="page-alert" />}
        {!state ? <Spin description="正在读取本地工作区…" /> : selection.type === 'collection' ? <DatabaseView key={selection.id} state={state} collectionId={selection.id} reload={reload} openNote={id => navigate({ type: 'note', id })} /> : selection.type === 'note' && note ? <NoteEditor key={`${note.id}:${note.hash}`} initial={note} openNote={id => navigate({ type: 'note', id })} setDirty={setDirty} onSaved={async saved => { setNote(saved); await reload(); }} /> : <>
          <Typography.Text type="secondary">YOUR PERSONAL WORKSPACE</Typography.Text>
          <Typography.Title>知识，留在自己手里。</Typography.Title>
          <Typography.Paragraph type="secondary">把思考写进笔记，用数据库连接它们。</Typography.Paragraph>
          <div className="collection-cards">{state.collections.map(c => <Card key={c.id} hoverable onClick={() => navigate({ type: 'collection', id: c.id })}><DatabaseOutlined /><Typography.Title level={4}>{c.name}</Typography.Title><Typography.Text type="secondary">{state.records.filter(r => r.collectionId === c.id).length} 条记录</Typography.Text></Card>)}</div>
          {!state.notes.length && !state.collections.length ? <Card><Empty description="工作区还是空的"><Space><Button type="primary" onClick={() => create('note')}>新建笔记</Button><Button onClick={() => create('collection')}>新建数据库</Button></Space></Empty></Card> : <Card title="笔记"><Space orientation="vertical" align="start">{state.notes.map(n => <Button type="text" icon={<FileMarkdownOutlined />} key={n.id} onClick={() => navigate({ type: 'note', id: n.id })}>{n.title}</Button>)}</Space></Card>}
          <Alert type="info" showIcon title="本地基础版本" description="Notion 全量迁移尚未验收。当前已支持 Markdown 笔记、基础属性、关联、汇总和本地基础公式。" className="page-alert" />
        </>}
      </Layout.Content>
    </Layout>
    <Modal title={creating === 'note' ? '新建笔记' : '新建数据库'} open={!!creating} onCancel={() => setCreating(undefined)} onOk={() => form.submit()} confirmLoading={saving} destroyOnHidden>
      <Form form={form} layout="vertical" onFinish={submitCreate}><Form.Item label="名称" name="name" rules={[{ required: true, whitespace: true, message: '请输入名称' }]}><Input autoFocus maxLength={80} /></Form.Item></Form>
    </Modal>
  </Layout>;
}
