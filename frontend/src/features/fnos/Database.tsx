import { useState } from 'react';
import { Pencil, RefreshCw, Trash2 } from 'lucide-react';
import { errorMessage, request } from '../../api';
import { useApi } from '../../query';
import { Button, Failure, Modal, State } from '../../ui';
import { Confirm } from '../settings/controls';

type Column = { name: string; type: string; editable: boolean; nullable: boolean };
type Row = { key: string | null; values: Record<string, unknown> };
type Tables = { database: string; backup_directory: string; tables: { name: string; label: string; editable: boolean }[] };
type Rows = { table: string; columns: Column[]; rows: Row[]; total: number; offset: number; limit: number; editable: boolean; deletable: boolean; readonly_reason: string };
type RecordValue = { table: string; key: string; columns: Column[]; revision: string; values: Record<string, unknown> };
type DeletePlan = { allowed: boolean; blocked: string[]; related: { table: string; count: number }[]; title?: string; path?: string; key: string; table: string; revision: string };
const numeric: Record<string, true> = { runtime: true, adult: true, gender: true };
const preferred = ['title', 'name', 'original_title', 'type', 'path', 'runtime', 'release_date', 'guid'];
const show = (value: unknown) => value === null ? 'NULL' : value === '' ? '空' : typeof value === 'object' ? JSON.stringify(value) : String(value);

export function DatabasePanel() {
  const tables = useApi<Tables>('/api/fnos-bridge/database/tables');
  const [table, setTable] = useState('item');
  const [offset, setOffset] = useState(0);
  const [search, setSearch] = useState('');
  const [query, setQuery] = useState('');
  const rowsPath = `/api/fnos-bridge/database/rows?${new URLSearchParams({ table, q: query, limit: '25', offset: String(offset) })}`;
  const rows = useApi<Rows>(tables.data ? rowsPath : null);
  const [record, setRecord] = useState<RecordValue>();
  const [values, setValues] = useState<Record<string, string | null>>({});
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState('');
  const [remove, setRemove] = useState<DeletePlan>();

  const columns = rows.data ? rows.data.columns.filter(column => preferred.includes(column.name)).slice(0, 8) : [];
  const visible = columns.length ? columns : (rows.data?.columns.slice(0, 8) ?? []);

  async function openRecord(row: Row) {
    if (!row.key) return;
    setBusy(true); setMessage('');
    try {
      const value = await request<RecordValue>(`/api/fnos-bridge/database/record?${new URLSearchParams({ table, key: row.key })}`);
      setRecord(value);
      setValues(Object.fromEntries(value.columns.filter(column => column.editable).map(column => {
        const current = value.values[column.name];
        return [column.name, current === null ? null : String(current)];
      })));
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); }
  }

  async function save() {
    if (!record) return;
    const changes: Record<string, unknown> = {};
    for (const column of record.columns.filter(item => item.editable)) {
      const value = values[column.name];
      const original = record.values[column.name];
      if (value === null || value === undefined) { if (original !== null) changes[column.name] = null; continue; }
      const next = numeric[column.name] ? Number(value) : value;
      if (next !== original && !(numeric[column.name] && Number(next) === Number(original))) changes[column.name] = next;
    }
    if (!Object.keys(changes).length) { setMessage('尚无修改。'); return; }
    setBusy(true); setMessage('');
    try {
      await request('/api/fnos-bridge/database/record', { method: 'PATCH', data: { table: record.table, key: record.key, revision: record.revision, changes } });
      setRecord(undefined); await rows.refetch(); setMessage('记录已保存并备份。');
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); }
  }

  async function prepareDelete(row: Row) {
    if (!row.key) return;
    setBusy(true); setMessage('');
    try {
      setRemove(await request<DeletePlan>(`/api/fnos-bridge/database/delete-preview?${new URLSearchParams({ table, key: row.key })}`));
    } catch (error) { setMessage(errorMessage(error)); }
    finally { setBusy(false); }
  }

  async function confirmDelete() {
    if (!remove) return;
    await request('/api/fnos-bridge/database/record', { method: 'DELETE', data: { table: remove.table, key: remove.key, revision: remove.revision } });
    setRemove(undefined); await rows.refetch(); setMessage('记录已删除，媒体文件保留。');
  }

  if (tables.isError) return <Failure title="数据库读取失败" error={tables.error} retry={tables.refetch} />;
  if (!tables.data) return <State title="正在读取影视数据库" mode="loading" />;
  return <section className="panel" aria-label="影视数据库">
    <div className="section-heading"><div><h2>影视数据库</h2><p>{tables.data.database} · 备份目录 {tables.data.backup_directory}</p></div>
      <Button disabled={rows.isFetching} onClick={() => void rows.refetch()}><RefreshCw size={15} aria-hidden />刷新数据</Button></div>
    <div className="filter-bar"><label>数据表<select value={table} onChange={event => { setTable(event.target.value); setOffset(0); setQuery(''); }}>{tables.data.tables.map(item => <option key={item.name} value={item.name}>{item.label} · {item.name}{item.editable ? '' : ' · 只读'}</option>)}</select></label>
      <form className="filter-bar" onSubmit={event => { event.preventDefault(); setQuery(search.trim()); setOffset(0); }}><label>搜索<input type="search" value={search} onChange={event => setSearch(event.target.value)} /></label><Button type="submit">查找</Button></form></div>
    {rows.isError ? <Failure title="数据表读取失败" error={rows.error} retry={rows.refetch} /> : !rows.data ? <State title="正在读取记录" mode="loading" /> : <>
      {rows.data.readonly_reason && <p className="notice">{rows.data.readonly_reason}</p>}
      <div className="fnos-database-table"><table><thead><tr>{visible.map(column => <th key={column.name}>{column.name}</th>)}{(rows.data.editable || rows.data.deletable) && <th>操作</th>}</tr></thead>
        <tbody>{rows.data.rows.map((row, index) => <tr key={row.key || index}>
          {visible.map(column => <td key={column.name} title={show(row.values[column.name])}>{show(row.values[column.name])}</td>)}
          {(rows.data.editable || rows.data.deletable) && <td className="actions">{row.key && rows.data.editable && <Button onClick={() => void openRecord(row)}><Pencil size={14} aria-hidden />编辑</Button>}
            {row.key && rows.data.deletable && <Button onClick={() => void prepareDelete(row)}><Trash2 size={14} aria-hidden />删除</Button>}</td>}
        </tr>)}</tbody></table></div>
      <div className="section-heading"><small>共 {rows.data.total} 条 · 显示 {rows.data.offset + 1}–{rows.data.offset + rows.data.rows.length}</small>
        <div className="actions"><Button disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - rows.data.limit))}>上一页</Button>
          <Button disabled={offset + rows.data.limit >= rows.data.total} onClick={() => setOffset(offset + rows.data.limit)}>下一页</Button></div></div>
    </>}
    {busy && <p role="status">正在处理数据库…</p>}
    {message && <p role="status">{message}</p>}
    {record && <Modal title="编辑数据库记录" onClose={() => { if (!busy) setRecord(undefined); }}>
      <p><code>{record.table} · {record.key}</code></p>
      <div className="stack">{record.columns.filter(column => column.editable).map(column => <label key={column.name}>{column.name}
        <input value={values[column.name] ?? ''} disabled={values[column.name] === null} type={numeric[column.name] ? 'number' : 'text'}
          onChange={event => setValues(current => ({ ...current, [column.name]: event.target.value }))} />
        {column.nullable && <span className="checkbox"><input type="checkbox" checked={values[column.name] === null}
          onChange={event => setValues(current => ({ ...current, [column.name]: event.target.checked ? null : '' }))} />设为 NULL</span>}
      </label>)}</div>
      <div className="actions"><Button disabled={busy} onClick={() => setRecord(undefined)}>取消</Button><Button className="primary" disabled={busy} onClick={() => void save()}>保存记录</Button></div>
    </Modal>}
    {remove && <Confirm title="删除数据库记录" label="确认删除" onClose={() => setRemove(undefined)} action={confirmDelete}
      detail={remove.allowed ? `将删除 ${remove.table} 中的“${remove.title || remove.key}”，并清理 ${remove.related.reduce((sum, item) => sum + item.count, 0)} 条关联记录；媒体文件保留，操作前会备份数据库。`
        : `暂不能删除：${remove.blocked.join('；')}`} />}
  </section>;
}
