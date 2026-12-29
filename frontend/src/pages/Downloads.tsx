import { useEffect, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { request } from '../api';
import { useApi } from '../query';
import { Button, Failure, Header, State } from '../ui';
import { Confirm, dateTime, QueryContent, segment } from '../features/settings/controls';
import { DownloadSettings } from '../features/downloads/Settings';
import { MagnetManager } from '../features/downloads/MagnetManager';
import { bytes, downloadState, eta, tagList } from '../features/downloads/model';
import type { Download, DownloadList, DownloadSnapshot } from '../features/downloads/model';
import '../features/settings/migration.css';

const date = (seconds: number) => seconds > 0 ? dateTime(seconds * 1000) : '—';
const progress = (item: Download) => <><span>{item.progress}%</span><progress value={item.progress} max={100} aria-label={`下载进度 ${item.name}`} /></>;
const columns: { key: keyof Download; label: string; render?: (item: Download) => ReactNode }[] = [
  { key: 'name', label: '名称' }, { key: 'size', label: '选定大小', render: item => bytes(item.size) },
  { key: 'progress', label: '进度', render: progress }, { key: 'state', label: '状态', render: item => downloadState(item.state) },
  { key: 'seeds', label: '种子' }, { key: 'peers', label: '用户' },
  { key: 'download_speed', label: '下载速度', render: item => `${bytes(item.download_speed)}/s` },
  { key: 'upload_speed', label: '上传速度', render: item => `${bytes(item.upload_speed)}/s` },
  { key: 'eta', label: '剩余时间', render: item => eta(item.eta) }, { key: 'ratio', label: '比率', render: item => item.ratio.toFixed(2) },
  { key: 'popularity', label: '流行度', render: item => item.popularity.toFixed(2) }, { key: 'category', label: '分类' }, { key: 'tags', label: '标签' },
  { key: 'added_on', label: '添加于', render: item => date(item.added_on) }, { key: 'completed_on', label: '完成于', render: item => date(item.completed_on) },
];

function Tasks({ snapshot, canManage, refresh }: { snapshot: DownloadSnapshot; canManage: boolean; refresh: () => Promise<unknown> }) {
  const [name, setName] = useState('');
  const [category, setCategory] = useState('');
  const [tag, setTag] = useState('');
  const [sort, setSort] = useState<{ key: keyof Download; ascending: boolean }>({ key: 'added_on', ascending: false });
  const [remove, setRemove] = useState<Download>();
  const items = useMemo(() => snapshot.items.filter(item => item.managed), [snapshot.items]);
  const categories = useMemo(() => [...new Set(items.map(item => item.category).filter(Boolean))].sort(), [items]);
  const tags = useMemo(() => [...new Set(items.flatMap(item => tagList(item.tags)))].sort(), [items]);
  const selectedCategory = categories.includes(category) ? category : '';
  const selectedTag = tags.includes(tag) ? tag : '';
  const visible = useMemo(() => {
    const search = name.trim().toLowerCase();
    return items.filter(item => (!search || item.name.toLowerCase().includes(search)) &&
      (!selectedCategory || item.category === selectedCategory) && (!selectedTag || tagList(item.tags).includes(selectedTag)))
      .sort((a, b) => {
        const left = a[sort.key];
        const right = b[sort.key];
        const result = typeof left === 'number' && typeof right === 'number' ? left - right : String(left).localeCompare(String(right));
        return sort.ascending ? result : -result;
      });
  }, [items, name, selectedCategory, selectedTag, sort]);
  const removeButton = (item: Download) => canManage && <Button onClick={() => setRemove(item)} aria-label={`删除种子 ${item.name}`}>删除种子</Button>;
  const sortBy = (key: keyof Download) => setSort(current => ({ key, ascending: current.key === key ? !current.ascending : true }));
  return <>
    <dl className="migration-metrics"><div><dt>已接管任务</dt><dd>{items.length}</dd></div>
      <div><dt>下载</dt><dd>{bytes(items.reduce((total, item) => total + item.download_speed, 0))}/s</dd></div>
      <div><dt>上传</dt><dd>{bytes(items.reduce((total, item) => total + item.upload_speed, 0))}/s</dd></div></dl>
    {items.length > 0 && <div className="filter-bar download-filters" aria-label="下载任务筛选">
      <label>搜索名称<input type="search" value={name} onChange={event => setName(event.target.value)} placeholder="输入任务名称" /></label>
      <label>分类<select value={selectedCategory} onChange={event => setCategory(event.target.value)}><option value="">全部分类</option>{categories.map(value => <option key={value}>{value}</option>)}</select></label>
      <label>标签<select value={selectedTag} onChange={event => setTag(event.target.value)}><option value="">全部标签</option>{tags.map(value => <option key={value}>{value}</option>)}</select></label>
      <Button onClick={() => { setName(''); setCategory(''); setTag(''); }}>重置筛选</Button>
    </div>}
    {visible.length === 0 ? <State title={items.length ? '没有符合筛选条件的任务' : '暂无已接管下载任务'} /> : <>
      <p role="status">显示 {visible.length} / {items.length} 个任务{snapshot.updated_at && ` · 更新于 ${dateTime(snapshot.updated_at)}`}</p>
      <div className="migration-table" role="region" aria-label="下载任务列表" tabIndex={0}><table><thead><tr>
        {columns.map(({ key, label }) => <th key={key} scope="col" aria-sort={sort.key === key ? sort.ascending ? 'ascending' : 'descending' : undefined}><Button onClick={() => sortBy(key)}>{label}{sort.key === key && (sort.ascending ? ' ↑' : ' ↓')}</Button></th>)}
        {canManage && <th scope="col">操作</th>}</tr></thead><tbody>{visible.map(item => <tr key={item.hash}>
          <th scope="row">{item.name}</th>{columns.slice(1).map(({ key, render }) => <td key={key}>{render ? render(item) : item[key] || (typeof item[key] === 'number' ? 0 : '—')}</td>)}
          {canManage && <td>{removeButton(item)}</td>}
        </tr>)}</tbody></table></div>
      <div className="migration-mobile-list"><div className="filter-bar"><label>排序<select value={sort.key} onChange={event => sortBy(event.target.value as keyof Download)}>{columns.map(({ key, label }) => <option key={key} value={key}>{label}</option>)}</select></label>
        <Button onClick={() => sortBy(sort.key)}>{sort.ascending ? '升序 ↑' : '降序 ↓'}</Button></div>
        {visible.map(item => <article key={item.hash}><h3>{item.name}</h3><p>{downloadState(item.state)} · {bytes(item.size)} · ↓ {bytes(item.download_speed)}/s</p>{progress(item)}
          <details><summary>任务详情</summary><dl className="facts">{columns.slice(4).map(({ key, label, render }) => <div key={key}><dt>{label}</dt><dd>{render ? render(item) : item[key] || (typeof item[key] === 'number' ? 0 : '—')}</dd></div>)}</dl></details>
          {removeButton(item)}</article>)}
      </div>
    </>}
    {remove && <Confirm title="删除种子" detail={`从下载器移除“${remove.name}”的种子记录，下载文件会保留。`} label="确认删除种子" onClose={() => setRemove(undefined)}
      action={async () => { await request(`/api/downloads/${segment(snapshot.id)}/${segment(remove.hash)}`, { method: 'DELETE' }); await refresh(); }} />}
  </>;
}

export default function Downloads({ canManage }: { canManage: boolean }) {
  const [params] = useSearchParams();
  const section = params.get('section');
  const settingsTab = params.get('tab') === 'settings';
  const magnetTab = params.get('tab') === 'magnet';
  const settings = canManage && settingsTab;
  const forbidden = !canManage && settingsTab;
  const downloads = useApi<DownloadList>(settings || forbidden || magnetTab ? null : '/api/downloads', data => data ? 5000 : false);
  const [selected, select] = useState('');
  useEffect(() => {
    if (settings && section === 'policy') document.getElementById('download-policy')?.scrollIntoView({ block: 'start' });
  }, [settings, section]);
  return <div className="migration-page">
    <Header title="下载管理" description={forbidden ? '下载联动设置仅管理员可用。' : settings ? '管理下载器连接、路径映射与接管策略。' : magnetTab ? '粘贴磁链由 JavSP 提交光鸭下载，本地校验通过后精确刮削。' : '查看接管范围内的下载任务与做种进度。'}><div className="actions">
      {settings || magnetTab || forbidden ? <Link className="button" to="/downloads">返回下载任务</Link>
        : <Button disabled={downloads.isFetching} onClick={() => void downloads.refetch()}>刷新下载</Button>}
    </div></Header>
    {canManage && <nav className="migration-tabs" aria-label="下载管理分类">
      <Link className="button" to="/downloads" aria-current={!settings && !magnetTab ? 'page' : undefined}>下载任务</Link>
      <Link className="button" to="/downloads?tab=magnet" aria-current={magnetTab ? 'page' : undefined}>磁链下载</Link>
      <Link className="button" to="/downloads?tab=settings" aria-current={settings ? 'page' : undefined}>下载联动设置</Link>
    </nav>}
    {magnetTab ? <MagnetManager canManage={canManage} />
      : settings ? <DownloadSettings />
      : forbidden ? <State title="权限不足" detail="只有管理员可以访问下载联动设置。" />
      : <QueryContent query={downloads} title="下载列表">{data => {
        const active = data.downloaders.find(item => item.id === selected) ?? data.downloaders[0];
        if (!active) return <State title="尚未添加下载器" detail={canManage ? '连接 qBittorrent 后可在这里查看任务。' : '请联系管理员添加下载器。'}>
          {canManage && <Link className="button primary" to="/downloads?tab=settings">配置下载器</Link>}</State>;
        return <section className="panel"><h2>下载任务</h2><div className="actions" role="group" aria-label="选择下载器">
          {data.downloaders.map(item => <Button key={item.id} aria-pressed={item.id === active.id} onClick={() => select(item.id)}>{item.name}</Button>)}
        </div>
          {active.error ? <Failure title={`${active.name}连接失败`} error={new Error(active.error)} retry={downloads.refetch} />
            : active.refreshing && !active.updated_at ? <State mode="loading" title="正在读取下载任务" />
            : !data.takeover_enabled ? <State title="尚未启用下载任务接管" detail={canManage ? '在下载联动设置中启用接管与做种策略后可查看匹配的任务。' : '请联系管理员启用下载任务接管。'} />
            : <Tasks key={active.id} snapshot={active} canManage={canManage} refresh={downloads.refetch} />}
        </section>;
      }}</QueryContent>}
  </div>;
}
