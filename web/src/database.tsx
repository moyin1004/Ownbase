import { useEffect, useState } from 'react';
import { Alert, App, Button, Checkbox, DatePicker, Form, Input, InputNumber, Modal, Popconfirm, Select, Space, Table, Tag, Tooltip, Typography } from 'antd';
import type { ColumnsType } from 'antd/es/table';
import { EllipsisOutlined, FileMarkdownOutlined, PlusOutlined } from '@ant-design/icons';
import dayjs from 'dayjs';
import type { Cell, Field, FieldConfig, FieldKind, RecordData, SavedView, State, ViewPreview } from './types';
import { api, errorMessage } from './types';

const labels: Record<FieldKind, string> = { text: '文本', number: '数字', checkbox: '复选框', date: '日期', relation: '关联 Relation', rollup: '汇总 Rollup', formula: '公式 Formula' };
const symbols: Record<FieldKind, string> = { text: 'T', number: '#', checkbox: '☑', date: '◷', relation: '↗', rollup: 'Σ', formula: 'ƒ' };

function labelValue(cell: Cell | undefined, field: Field, state: State) {
  if (cell?.error) return `错误：${cell.error}`;
  if (cell?.value == null) return '';
  if (field.kind === 'relation' && Array.isArray(cell.value)) return cell.value.map(id => state.records.find(r => r.id === id)?.title || id).join('、');
  if (Array.isArray(cell.value)) return cell.value.map(v => typeof v === 'object' ? JSON.stringify(v) : String(v)).join('、');
  return typeof cell.value === 'object' ? JSON.stringify(cell.value) : String(cell.value);
}

function CellEditor({ record, field, state, onSave, openNote }: { record: RecordData; field: Field; state: State; onSave: (recordId: string, fieldId: string, value: unknown) => Promise<void>; openNote: (id: string) => void }) {
  const cell = state.cells[record.id]?.[field.id];
  const value = cell?.value;
  const save = (next: unknown) => { if (JSON.stringify(value) !== JSON.stringify(next)) void onSave(record.id, field.id, next); };
  const name = `${record.title} ${field.name}`;
  if (field.config.notionType) {
    const label = labelValue(cell && { ...cell, error: undefined }, field, state);
    const refs = field.kind === 'relation' && Array.isArray(value) ? value : [];
    return <Space size="small" wrap>
      {refs.length ? refs.map(id => {
        const target = state.records.find(item => item.id === id);
        return target?.noteId ? <Button key={id} type="link" size="small" onClick={() => openNote(target.noteId!)}>{target.title}</Button> : <Typography.Text key={id}>{id}</Typography.Text>;
      }) : <Typography.Text>{label || '—'}</Typography.Text>}
      {cell?.error && <Tooltip title={cell.error}><Tag color="warning">待核对</Tag></Tooltip>}
      {!cell?.error && ['formula', 'rollup'].includes(field.config.notionType) && <Tag>来源快照</Tag>}
    </Space>;
  }
  if (cell?.error) return <Tooltip title={cell.error}><Tag color="error">{cell.error}</Tag></Tooltip>;
  if (field.kind === 'formula' || field.kind === 'rollup' || field.config.inverseFieldId) return <Typography.Text>{labelValue(cell, field, state) || '—'}</Typography.Text>;
  switch (field.kind) {
    case 'checkbox': return <Checkbox aria-label={name} checked={value === true} onChange={event => save(event.target.checked)} />;
    case 'number': return <InputNumber aria-label={name} variant="borderless" defaultValue={typeof value === 'number' ? value : undefined} onPressEnter={event => event.currentTarget.blur()} onBlur={event => { const raw = event.target.value.trim(); save(raw === '' ? null : Number(raw)); }} />;
    case 'date': return <DatePicker aria-label={name} variant="borderless" value={typeof value === 'string' ? dayjs(value) : null} onChange={date => save(date ? date.format('YYYY-MM-DD') : null)} />;
    case 'relation': return <Select aria-label={name} className="relation-select" variant="borderless" allowClear mode={field.config.multiple ? 'multiple' : undefined} value={field.config.multiple ? (value as string[] || []) : (value as string[] || [])[0]} options={state.records.filter(r => r.collectionId === field.config.targetCollectionId).map(r => ({ value: r.id, label: r.title }))} onChange={next => save(Array.isArray(next) ? next : next ? [next] : [])} />;
    default: return <Input aria-label={name} variant="borderless" defaultValue={typeof value === 'string' ? value : ''} onPressEnter={event => event.currentTarget.blur()} onBlur={event => save(event.target.value || null)} />;
  }
}

export function DatabaseView({ state, collectionId, reload, openNote }: { state: State; collectionId: string; reload: () => Promise<void>; openNote: (id: string) => void }) {
  const { message } = App.useApp();
  const [query, setQuery] = useState('');
  const [editingField, setEditingField] = useState<Field | 'new'>();
  const [editingRecord, setEditingRecord] = useState<RecordData | 'new'>();
  const [recordForm] = Form.useForm<{ title: string; noteId?: string }>();
  const [saving, setSaving] = useState(false);
  const [views, setViews] = useState<SavedView[]>([]);
  const [viewId, setViewId] = useState('');
  const [viewLoad, setViewLoad] = useState<{ id: string; preview?: ViewPreview; error?: string }>();
  const collection = state.collections.find(c => c.id === collectionId);
  const fields = state.fields.filter(f => f.collectionId === collectionId);
  const view = viewLoad?.id === viewId ? viewLoad : undefined;
  const preview = view?.preview;

  useEffect(() => {
    let active = true;
    void api<SavedView[]>(`collections/${collectionId}/views`).then(available => {
      if (active) setViews(available);
    }).catch(e => { if (active) void message.error(errorMessage(e)); });
    return () => { active = false; };
  }, [collectionId, message]);

  useEffect(() => {
    if (!viewId) return;
    let active = true;
    void api<ViewPreview>(`collections/${collectionId}/views/${viewId}`).then(result => {
      if (active) setViewLoad({ id: viewId, preview: result });
    }).catch(e => { if (active) setViewLoad({ id: viewId, error: errorMessage(e) }); });
    return () => { active = false; };
  }, [collectionId, viewId, state]);

  async function saveCell(recordId: string, fieldId: string, value: unknown) {
    try { await api(`records/${recordId}/values/${fieldId}`, 'PUT', { value }); await reload(); }
    catch (e) { void message.error(errorMessage(e)); await reload(); }
  }

  function editRecord(record: RecordData | 'new') { recordForm.resetFields(); if (record !== 'new') recordForm.setFieldsValue(record); setEditingRecord(record); }

  const byId = new Map(fields.map(field => [field.id, field]));
  const titleWidth = preview?.columns.find(column => byId.get(column.fieldId)?.config.notionType === 'title')?.width;
  const visibleFields = preview?.usesColumns
    ? preview.columns.flatMap(column => {
      const field = byId.get(column.fieldId);
      return field && field.config.notionType !== 'title' ? [{ field, width: column.width }] : [];
    })
    : fields.map(field => ({ field, width: undefined }));
  const columns: ColumnsType<RecordData> = [{ title: '标题', dataIndex: 'title', key: 'title', width: titleWidth || 250, fixed: 'left', sorter: viewId ? undefined : (a, b) => a.title.localeCompare(b.title, 'zh-CN'), render: (_, record) => <Button type="text" className="record-title" icon={record.noteId ? <FileMarkdownOutlined /> : undefined} onClick={() => editRecord(record)}>{record.title}</Button> }, ...visibleFields.map(({ field, width }) => ({
    key: field.id, width: width || (field.kind === 'relation' ? 250 : 190),
    title: <Space size={6}><Typography.Text type="secondary">{symbols[field.kind]}</Typography.Text><span>{field.name}</span><Button size="small" type="text" disabled={!!field.config.notionType} aria-label={`${field.name} 字段设置`} icon={<EllipsisOutlined />} onClick={event => { event.stopPropagation(); setEditingField(field); }} /></Space>,
    className: field.kind === 'rollup' || field.kind === 'formula' ? 'computed-cell' : '',
    sorter: viewId ? undefined : (a: RecordData, b: RecordData) => {
      const x = state.cells[a.id]?.[field.id]?.value, y = state.cells[b.id]?.[field.id]?.value;
      if (x == null) return y == null ? 0 : 1; if (y == null) return -1;
      return typeof x === 'number' && typeof y === 'number' ? x - y : String(x).localeCompare(String(y), 'zh-CN', { numeric: true });
    },
    render: (_: unknown, record: RecordData) => <CellEditor key={`${record.id}:${field.id}:${JSON.stringify(state.cells[record.id]?.[field.id])}`} record={record} field={field} state={state} onSave={saveCell} openNote={openNote} />,
  }))];
  const collectionRecords = state.records.filter(record => record.collectionId === collectionId);
  const recordsById = new Map(collectionRecords.map(record => [record.id, record]));
  const viewRecords = viewId ? (preview?.records || []).flatMap(id => {
    const record = recordsById.get(id);
    return record ? [record] : [];
  }) : collectionRecords;
  const records = query ? viewRecords.filter(r => `${r.title} ${visibleFields.map(({ field }) => labelValue(state.cells[r.id]?.[field.id], field, state)).join(' ')}`.toLowerCase().includes(query.toLowerCase())) : viewRecords;
  const viewError = view?.error || preview?.unavailable;
  const warnings = [...new Set(preview?.warnings || [])];
  if (preview?.unknownRows) warnings.unshift(`${preview.unknownRows} 条记录缺少可用的筛选值，待补齐`);

  return <>
    <Typography.Text type="secondary">DATABASE</Typography.Text><Typography.Title>{collection?.name}</Typography.Title>
    <div className="toolbar"><Space wrap>{views.length > 0 && <Select aria-label="选择保存的视图" showSearch={{ optionFilterProp: 'label' }} value={viewId} onChange={id => { setViewLoad(undefined); setViewId(id); }} style={{ minWidth: 180 }} options={[{ value: '', label: '全部记录' }, ...views.map(saved => ({ value: saved.id, label: saved.name || saved.kind }))]} />}<Input.Search placeholder="搜索此数据库…" aria-label="搜索记录" value={query} onChange={e => setQuery(e.target.value)} allowClear className="database-search" /></Space><Space><Button icon={<PlusOutlined />} onClick={() => setEditingField('new')}>添加字段</Button><Button type="primary" icon={<PlusOutlined />} onClick={() => editRecord('new')}>新建记录</Button></Space></div>
    {viewError && <Alert type="warning" showIcon title={viewError} action={<Button onClick={() => setViewId('')}>查看全部记录</Button>} />}
    {!viewError && warnings.length > 0 && <Alert type="info" showIcon title="视图预览" description={warnings.join('。')} className="page-alert" />}
    {!viewError && <Table key={viewId} rowKey="id" columns={columns} dataSource={records} loading={!!viewId && !view} scroll={{ x: 'max-content' }} pagination={{ defaultPageSize: 20, showSizeChanger: true, showTotal: total => `${total} 条记录` }} bordered size="middle" />}
    {!!editingField && <FieldDialog key={editingField === 'new' ? 'new' : editingField.id} field={editingField === 'new' ? undefined : editingField} collectionId={collectionId} state={state} onClose={() => setEditingField(undefined)} reload={reload} />}
    <Modal open={!!editingRecord} title={editingRecord === 'new' ? '新建记录' : '记录详情'} onCancel={() => setEditingRecord(undefined)} onOk={() => recordForm.submit()} confirmLoading={saving} destroyOnHidden>
      <Form form={recordForm} layout="vertical" onFinish={async values => { setSaving(true); try { if (editingRecord === 'new') await api('records', 'POST', { collectionId, title: values.title }); else if (editingRecord) await api(`records/${editingRecord.id}`, 'PUT', { title: values.title, noteId: values.noteId || '' }); await reload(); setEditingRecord(undefined); } catch (e) { void message.error(errorMessage(e)); } finally { setSaving(false); } }}>
        <Form.Item label="标题" name="title" rules={[{ required: true, whitespace: true, message: '请输入标题' }]}><Input /></Form.Item>
        {editingRecord && editingRecord !== 'new' && <><Form.Item label="关联正文笔记" name="noteId"><Select allowClear options={state.notes.map(n => ({ value: n.id, label: n.title }))} /></Form.Item><Typography.Paragraph type="secondary">关联笔记后，记录标题跟随笔记标题；删除记录会保留笔记文件。</Typography.Paragraph><Space>{editingRecord.noteId && <Button onClick={() => { openNote(editingRecord.noteId!); setEditingRecord(undefined); }}>打开正文</Button>}<Popconfirm title="删除记录及其关联？正文笔记会保留。" onConfirm={async () => { try { await api(`records/${editingRecord.id}`, 'DELETE'); await reload(); setEditingRecord(undefined); } catch (e) { void message.error(errorMessage(e)); } }}><Button danger>删除记录</Button></Popconfirm></Space></>}
      </Form>
    </Modal>
  </>;
}

function FieldDialog({ field, collectionId, state, onClose, reload }: { field?: Field; collectionId: string; state: State; onClose: () => void; reload: () => Promise<void> }) {
  const { message } = App.useApp();
  const [form] = Form.useForm<{ name: string; kind: FieldKind; config: FieldConfig }>();
  const [saving, setSaving] = useState(false);
  const kind = Form.useWatch('kind', form) || field?.kind || 'text';
  const target = Form.useWatch(['config', 'targetCollectionId'], form);
  const relationId = Form.useWatch(['config', 'relationFieldId'], form);
  const aggregation = Form.useWatch(['config', 'aggregation'], form);
  const relations = state.fields.filter(f => f.collectionId === collectionId && f.kind === 'relation');
  const relation = relations.find(f => f.id === relationId);
  return <Modal open title={field ? '编辑字段' : '添加字段'} onCancel={onClose} onOk={() => form.submit()} confirmLoading={saving} destroyOnHidden>
    <Form form={form} layout="vertical" preserve={false} initialValues={{ name: field?.name || '', kind: field?.kind || 'text', config: { ...field?.config, expression: field?.displayExpression || field?.config.expression || '', multiple: field?.config.multiple || false, aggregation: field?.config.aggregation || 'sum' } }} onFinish={async values => { setSaving(true); try { await api('fields', 'POST', { ...values, id: field?.id || '', collectionId, config: values.config || {} }); await reload(); onClose(); } catch (e) { void message.error(errorMessage(e)); } finally { setSaving(false); } }}>
      <Form.Item label="字段名称" name="name" rules={[{ required: true, whitespace: true, message: '请输入字段名称' }]}><Input /></Form.Item>
      <Form.Item label="类型" name="kind"><Select disabled={!!field} options={Object.entries(labels).map(([value, label]) => ({ value, label }))} /></Form.Item>
      {kind === 'relation' && <>
        <Form.Item label="关联数据库" name={['config', 'targetCollectionId']} rules={[{ required: true, message: '请选择数据库' }]}><Select disabled={!!field} options={state.collections.map(c => ({ value: c.id, label: c.name }))} onChange={() => form.setFieldValue(['config', 'inverseFieldId'], undefined)} /></Form.Item>
        <Form.Item label="反向读取（留空表示正向关联）" name={['config', 'inverseFieldId']}><Select disabled={!!field} allowClear options={state.fields.filter(f => f.kind === 'relation' && !f.config.inverseFieldId && f.collectionId === target && f.config.targetCollectionId === collectionId).map(f => ({ value: f.id, label: f.name }))} /></Form.Item>
        <Form.Item name={['config', 'multiple']} valuePropName="checked"><Checkbox>允许多条关联（反向读取必须开启）</Checkbox></Form.Item>
      </>}
      {kind === 'rollup' && <>
        <Form.Item label="沿关联字段" name={['config', 'relationFieldId']} rules={[{ required: true, message: '请选择关联字段' }]}><Select options={relations.map(f => ({ value: f.id, label: f.name }))} onChange={() => form.setFieldValue(['config', 'targetFieldId'], undefined)} /></Form.Item>
        <Form.Item label="聚合方式" name={['config', 'aggregation']} rules={[{ required: true }]}><Select options={[['count', '关联记录数'], ['sum', '求和'], ['average', '平均值'], ['min', '最小值'], ['max', '最大值'], ['collect', '收集值'], ['unique', '去重值']].map(([value, label]) => ({ value, label }))} /></Form.Item>
        {aggregation !== 'count' && <Form.Item label="读取目标字段" name={['config', 'targetFieldId']} rules={[{ required: true, message: '请选择目标字段' }]}><Select options={state.fields.filter(f => f.collectionId === relation?.config.targetCollectionId).map(f => ({ value: f.id, label: f.name }))} /></Form.Item>}
      </>}
      {kind === 'formula' && <><Form.Item label="表达式" name={['config', 'expression']} rules={[{ required: true, message: '请输入表达式' }]}><Input.TextArea rows={4} placeholder={'prop("预算工时") - prop("已用工时")'} /></Form.Item><Typography.Paragraph type="secondary">支持算术、比较、&amp;&amp; / ||、if、empty、round、abs、concat、today、now。字段按稳定 ID 绑定。这是本地基础语法，尚不代表 Notion Formula 兼容。</Typography.Paragraph></>}
      {field && <Popconfirm title="删除字段及其值？被其他字段依赖时会拒绝删除。" onConfirm={async () => { try { await api(`fields/${field.id}`, 'DELETE'); await reload(); onClose(); } catch (e) { void message.error(errorMessage(e)); } }}><Button danger>删除字段</Button></Popconfirm>}
    </Form>
  </Modal>;
}
