export interface Collection { id: string; name: string }
export type FieldKind = 'text' | 'number' | 'checkbox' | 'date' | 'relation' | 'rollup' | 'formula';
export interface FieldConfig {
  notionType?: string;
  targetCollectionId?: string;
  multiple?: boolean;
  inverseFieldId?: string;
  relationFieldId?: string;
  targetFieldId?: string;
  aggregation?: string;
  expression?: string;
}
export interface Field { id: string; collectionId: string; name: string; kind: FieldKind; config: FieldConfig; displayExpression?: string }
export interface RecordData { id: string; collectionId: string; title: string; noteId?: string }
export interface Cell { value: unknown; error?: string; sourceStatus?: string }
export interface Block { id: string; kind: string; markdown: string }
export interface Note { readOnly?: boolean; id: string; title: string; hash: string; body: string; blocks: Block[]; html?: string }
export interface State { collections: Collection[]; fields: Field[]; records: RecordData[]; cells: Record<string, Record<string, Cell>>; notes: Note[] }
export interface SavedView { id: string; name: string; kind: string }
export interface ViewPreview {
  records: string[];
  columns: { fieldId: string; width?: number }[];
  usesColumns: boolean;
  unknownRows: number;
  unavailable?: string;
  warnings: string[];
}
export type Selection = { type: 'home' } | { type: 'collection' | 'note'; id: string };

export async function api<T>(path: string, method = 'GET', data?: unknown): Promise<T> {
  const response = await fetch(`/api/${path}`, {
    method,
    headers: method === 'GET' ? {} : { 'Content-Type': 'application/json' },
    body: data === undefined ? undefined : JSON.stringify(data),
  });
  const result = await response.json();
  if (!response.ok) throw new Error(result.error || `请求失败：${response.status}`);
  return result as T;
}

export function errorMessage(error: unknown): string { return error instanceof Error ? error.message : '操作失败'; }
