import { useEffect, useMemo, useRef, useState } from 'react';
import { ArrowUp, FileVideo, Folder, RotateCw } from 'lucide-react';
import { useMutation } from '@tanstack/react-query';
import { errorMessage, post, request } from '../api';
import type { Browse } from '../types';
import { Button, Modal, State } from '../ui';
import {
  absolutePath, breadcrumbs, browserChoice, browserChoiceLabel, emptyHint, entrySelectable, formatBytes, formatMtime,
  visibleEntries,
} from './path-browser';
import type { BrowserEntry, BrowserKind, HistoryKey, PathHistory } from './path-browser';

const titles: Record<BrowserKind, string> = { any: '选择容器路径', directory: '选择容器文件夹', file: '选择容器视频文件' };

export function PathBrowser({ docker, kind = 'any', historyKey = 'scrape', initialPath, choose, close }: {
  docker: boolean; kind?: BrowserKind; historyKey?: HistoryKey; initialPath?: string;
  choose: (path: string) => void; close: () => void;
}) {
  const [address, setAddress] = useState('');
  const [data, setData] = useState<Browse>();
  const [history, setHistory] = useState<PathHistory>({});
  const [selected, setSelected] = useState<string>();
  const [filter, setFilter] = useState('');
  const [onlyUnscraped, setOnlyUnscraped] = useState(false);
  const [loading, setLoading] = useState(docker);
  const [error, setError] = useState('');
  const revision = useRef(0);
  const controller = useRef<AbortController | undefined>(undefined);
  const list = useRef<HTMLUListElement>(null);
  const addressInput = useRef<HTMLInputElement>(null);
  const editedAddress = useRef(false);
  const system = useMutation({
    mutationFn: (value: 'directory' | 'file') => post<{ path?: string }>('/api/path/select', { kind: value }),
    onSuccess: value => { if (value.path) { choose(value.path); close(); } },
  });

  const entries = useMemo(() => visibleEntries(data?.entries ?? [], filter, onlyUnscraped), [data, filter, onlyUnscraped]);
  const selectedEntry = entries.find(entry => entry.path === selected);
  const choice = browserChoice(kind, data?.path, selectedEntry);
  const crumbs = breadcrumbs(data?.path ?? absolutePath(address) ?? '/');
  const current = data?.path;
  const missingVideo = kind === 'file' && Boolean(data?.entries.length) && !data?.entries.some(entry => entry.kind === 'file');
  const recent = (history.recent ?? []).slice(0, 5);

  useEffect(() => {
    if (selected && !entries.some(entry => entry.path === selected)) setSelected(undefined);
  }, [entries, selected]);
  useEffect(() => {
    list.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' });
  }, [selected]);

  async function remember(path: string) {
    if (!path) return;
    try {
      const record = await request<PathHistory>('/api/path-history', { method: 'PUT', data: { key: historyKey, path } });
      setHistory({ last: record.last, recent: record.recent ?? [] });
    } catch { /* 历史记录失败不影响浏览 */ }
  }

  async function browse(path: string, fallback = false): Promise<void> {
    const id = ++revision.current;
    controller.current?.abort();
    const requestController = new AbortController();
    controller.current = requestController;
    editedAddress.current = false;
    setLoading(true); setError(''); setData(undefined); setSelected(undefined); setAddress(path);
    try {
      const value = await request<Browse>(`/api/path/browse?${new URLSearchParams({ path })}`, { signal: requestController.signal });
      if (id !== revision.current) return;
      setData(value); if (!editedAddress.current) setAddress(value.path); setLoading(false);
      void remember(value.path);
    } catch (failure) {
      if (id !== revision.current) return;
      if (fallback && path !== '/') { await browse('/'); return; }
      setLoading(false); setError(errorMessage(failure));
    }
  }

  useEffect(() => {
    if (!docker) return;
    let alive = true;
    const initialRevision = revision.current;
    void (async () => {
      let start = absolutePath(initialPath ?? '');
      try {
        const value = await request<{ histories: Record<string, PathHistory> }>('/api/path-history');
        if (!alive) return;
        const record = value.histories?.[historyKey];
        setHistory(record ?? {});
        start ??= absolutePath(record?.last ?? '');
      } catch { /* 历史读取失败时仍从根目录开始 */ }
      if (alive && revision.current === initialRevision) await browse(start ?? '/', true);
    })();
    return () => {
      alive = false;
      revision.current += 1;
      controller.current?.abort();
    };
    // 对话框只初始化一次；初始路径由打开入口固定。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  function go(value = addressInput.current?.value ?? address): void {
    const path = absolutePath(value);
    if (!path) { setError('请输入容器内的绝对路径，例如 /video。'); return; }
    void browse(path);
  }

  function activate(entry: BrowserEntry): void {
    if (entry.kind === 'directory') { void browse(entry.path); return; }
    if (kind === 'directory') return;
    choose(entry.path); close(); void remember(entry.path);
  }

  function submitChoice(): void {
    if (!choice || loading) return;
    choose(choice); close(); void remember(choice);
  }

  function moveSelection(delta: number): void {
    if (!entries.length) return;
    const index = entries.findIndex(entry => entry.path === selected);
    const next = index < 0 ? (delta > 0 ? 0 : entries.length - 1) : (index + delta + entries.length) % entries.length;
    setSelected(entries[next].path);
  }

  if (!docker) return <Modal title="本机文件选择" onClose={close}>
    <p>选择窗口会在运行 JavSP WEB 的电脑上打开。</p>
    <div className="actions">
      {kind !== 'file' && <Button disabled={system.isPending} onClick={() => system.mutate('directory')}>目录</Button>}
      {kind !== 'directory' && <Button disabled={system.isPending} onClick={() => system.mutate('file')}>视频文件</Button>}
    </div>
    {system.isError && <p className="error-text" role="alert">{errorMessage(system.error)}</p>}
    <div className="actions"><Button onClick={close}>取消</Button></div>
  </Modal>;

  return <Modal title={titles[kind]} onClose={close}>
    <p>{kind === 'directory' ? '进入文件夹后选择当前目录，或继续浏览下一级。' : kind === 'file'
      ? '进入文件夹后选择一个视频文件。' : '可选择文件夹，也可进入文件夹选择视频文件。'}</p>
    <div className="browser-address">
      <label className="sr-only" htmlFor="path-browser-address">容器内路径</label>
      <input ref={addressInput} id="path-browser-address" value={address} maxLength={2048} placeholder="/video"
        onChange={event => { editedAddress.current = true; setAddress(event.target.value); }}
        onKeyDown={event => { if (event.key === 'Enter') { event.preventDefault(); go(event.currentTarget.value); } }} />
      <Button onClick={() => go()}>前往</Button>
    </div>
    <nav className="browser-breadcrumb" aria-label="路径导航">
      {crumbs.map((crumb, index) => <span key={crumb.path}>
        {index > 0 && <span aria-hidden="true">/</span>}
        <Button aria-current={crumb.path === current ? 'page' : undefined} onClick={() => void browse(crumb.path)}>{crumb.label}</Button>
      </span>)}
    </nav>
    <div className="browser-toolbar">
      <div className="actions">
        <Button disabled={!data?.parent || loading} onClick={() => data?.parent && void browse(data.parent)}><ArrowUp size={15} aria-hidden />上一级</Button>
        <Button disabled={!current || loading} onClick={() => current && void browse(current)}><RotateCw size={15} aria-hidden />刷新</Button>
        <span className="chip">{entries.length} 项</span>
      </div>
      <div className="browser-filters">
        <input type="search" aria-label="筛选当前目录" placeholder="筛选名称" value={filter} onChange={event => setFilter(event.target.value)} />
        <label className="check"><input type="checkbox" checked={onlyUnscraped} onChange={event => setOnlyUnscraped(event.target.checked)} />只看未刮削</label>
      </div>
    </div>
    {recent.length > 0 && <div className="browser-recent" aria-label="最近访问">
      <span>最近访问：</span>{recent.map(path => <Button key={path} title={path} onClick={() => void browse(path)}>
        {path.split('/').filter(Boolean).pop() || '/'}
      </Button>)}
    </div>}
    {error ? <div className="browser-error" role="alert">
      <strong>无法打开此目录</strong><p>{error}</p>
      <p>检查容器挂载与目录权限，或更换路径后重试。</p>
      <Button onClick={() => void browse('/')}>返回根目录</Button>
    </div> : loading ? <State title="正在读取目录" mode="loading" /> : !data ? null
      : entries.length === 0 ? <div className="browser-empty">
        <strong>{data.entries.length ? '没有匹配的内容' : kind === 'file' ? '没有可选的视频文件' : '此文件夹为空'}</strong>
        <span>{emptyHint(kind, data.entries.length > 0)}</span>
      </div> : <>
        {missingVideo && <p className="browser-hint" role="status">当前目录没有视频文件；请进入子文件夹、返回上一级或更换目录。</p>}
        <ul ref={list} className="browser-list" role="listbox" aria-label="目录内容" tabIndex={0}
        onKeyDown={event => {
          if (event.key === 'ArrowDown') { event.preventDefault(); moveSelection(1); }
          else if (event.key === 'ArrowUp') { event.preventDefault(); moveSelection(-1); }
          else if (event.key === 'Enter' && selectedEntry) { event.preventDefault(); activate(selectedEntry); }
          else if (event.key === 'Backspace' && data.parent) { event.preventDefault(); void browse(data.parent); }
        }}>
        {entries.map(entry => <li key={entry.path}>
          <div role="option" tabIndex={-1} aria-selected={entry.path === selected}
            className={`browser-row${entry.path === selected ? ' selected' : ''}${entrySelectable(kind, entry) ? '' : ' disabled'}`}
            onClick={() => setSelected(entry.path)} onDoubleClick={() => activate(entry)}>
            {entry.kind === 'directory' ? <Folder size={17} aria-hidden /> : <FileVideo size={17} aria-hidden />}
            <span className="browser-name" title={entry.name}>{entry.name}</span>
            <span className="browser-status">{entry.kind === 'directory'
              ? (entry.scraped === true ? '含 NFO' : '—')
              : (typeof entry.scraped === 'boolean' ? (entry.scraped ? '资料有效' : '无有效 NFO') : '—')}</span>
            <span className="browser-meta">{entry.kind === 'directory' ? '文件夹'
              : [formatBytes(entry.size), formatMtime(entry.mtime)].filter(Boolean).join(' · ')}</span>
            {entry.kind === 'directory'
              ? <Button onClick={event => { event.stopPropagation(); setSelected(entry.path); void browse(entry.path); }}>进入</Button>
              : kind !== 'directory' ? <Button onClick={event => { event.stopPropagation(); setSelected(entry.path); choose(entry.path); close(); void remember(entry.path); }}>选择</Button> : null}
          </div>
        </li>)}
        </ul>
      </>}
    <div className="browser-selection">
      <span>将选择</span><code>{loading ? '正在读取目录…' : error ? '请打开可访问的目录' : choice || '请选择一个视频文件'}</code>
    </div>
    <div className="actions"><Button onClick={close}>取消</Button>
      <Button className="primary" disabled={!choice || loading || Boolean(error)} onClick={submitChoice}>{browserChoiceLabel(kind, selectedEntry)}</Button></div>
  </Modal>;
}
