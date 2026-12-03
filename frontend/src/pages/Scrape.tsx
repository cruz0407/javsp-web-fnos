import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { RefreshCw } from 'lucide-react';
import { scrapeTaskPage } from '../features/scrape/model';
import { OrganizeForm } from '../organize/OrganizeForm';
import { useApi } from '../query';
import type { TaskList } from '../types';
import { Button, Failure, Header, State, stateLabel, taskRoute } from '../ui';
import '../features/scrape/scrape.css';

const statusFilters = [
  ['running', '执行中', 'executing'], ['queued', '排队中', 'queued'], ['failed', '失败', 'failed'], ['succeeded', '已完成', 'succeeded'],
] as const;
const sources: Record<string, string> = { manual: '手动', schedule: '定时', download: '下载联动' };

type ScrapeTasks = Omit<TaskList, 'items'> & {
  items: (TaskList['items'][number] & { source?: string })[];
  metrics: Record<typeof statusFilters[number][2] | 'total', number>;
};

function ScrapeQueue() {
  const [status, setStatus] = useState('');
  const [offset, setOffset] = useState(0);
  const [search, setSearch] = useState('');
  const [searchInput, setSearchInput] = useState('');
  const params = new URLSearchParams({ view: 'all', limit: '12', offset: String(offset) });
  if (status) params.set('status', status);
  if (search) params.set('query', search);
  const query = useApi<ScrapeTasks>(`/api/tasks?${params}`, data => data?.metrics.executing || data?.metrics.queued ? 2500 : 10000);
  const page = query.data;
  const paging = page && scrapeTaskPage(page);

  function filter(value: string) {
    setStatus(value);
    setOffset(0);
  }
  function submitSearch(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setSearch(searchInput.trim());
    setOffset(0);
  }

  return <section className="panel scrape-queue" aria-labelledby="scrape-queue-title">
    <div className="scrape-heading"><div><h2 id="scrape-queue-title">任务与进度</h2><p>手动、定时和下载联动任务。</p></div>
      <Button disabled={query.isFetching} onClick={() => void query.refetch()}><RefreshCw size={16} aria-hidden />刷新任务</Button></div>
    <div className="scrape-metrics" role="group" aria-label="全局任务状态">
      {statusFilters.map(([value, label, metric]) => <Button key={value} aria-pressed={value === status} onClick={() => filter(value)}>
        <strong>{page?.metrics[metric] ?? '—'}</strong><span>{label}</span>
      </Button>)}
    </div>
    <form className="filter-bar" onSubmit={submitSearch}>
      <label>搜索任务<input type="search" placeholder="路径、标题、番号或演员" value={searchInput} onChange={event => setSearchInput(event.target.value)} /></label>
      <label>任务状态<select value={status} onChange={event => filter(event.target.value)}>
        <option value="">全部</option>{statusFilters.map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        <option value="cancelled">已取消</option>
      </select></label>
      <Button type="submit">搜索</Button>
    </form>
    {query.isError ? <Failure title="任务列表加载失败" error={query.error} retry={query.refetch} /> : !page ? <State mode="loading" title="正在读取任务" /> : <>
      {page.warnings?.map((warning, index) => <p key={index} className="notice">{typeof warning === 'string' ? warning : warning.error || warning.message || warning.name}</p>)}
      {!page.items.length ? <State title={status || search ? '没有符合条件的任务' : '暂无刮削任务'}
        detail={status || search ? '更改筛选条件后再查看。' : '检查路径并提交扫描后，任务会显示在这里。'} /> : <>
        <ul className="scrape-tasks">{page.items.map(task => <li key={task.id}>
          <Link to={taskRoute(task.id)}>
            <div className="scrape-heading"><strong>{task.name || task.file_name || task.id}</strong>
              <span className={`chip${task.status === 'failed' ? ' warning' : ''}`}>{stateLabel(task.status)}</span></div>
            <small>{sources[task.source || 'manual'] ?? task.source}{task.task_type === 'scan' ? ' · 扫描' : task.task_type === 'artwork_repair' ? ' · 补图' : ''}{task.preset_name ? ` · ${task.preset_name}` : ''}</small>
            {task.error && <p className="error-text">{task.error}</p>}
          </Link>
        </li>)}</ul>
        {paging && <div className="scrape-heading scrape-pagination">
          <small>第 {paging.first}–{paging.last} 条，共 {page.total} 条</small>
          <div className="actions"><Button disabled={paging.previous === undefined} onClick={() => setOffset(paging.previous!)}>上一页</Button>
            <Button disabled={paging.next === undefined} onClick={() => setOffset(paging.next!)}>下一页</Button></div>
        </div>}
      </>}
    </>}
  </section>;
}

export default function Scrape({ canManage = false }: { canManage?: boolean }) {
  return <div className="scrape-page">
    <Header title="刮削" description="检查视频和 NFO，提交现有刮削流程，跟踪每项任务。" />
    <div className="actions scrape-links">
      <Link className="button" to="/organize">整理记录</Link>
      <Link className="button" to="/fnos-bridge">飞牛同步</Link>
      <a className="button" href="/#presets">管理预设 ↗</a>
      {canManage && <><a className="button" href="/#auto-scrape">自动化规则 ↗</a><a className="button" href="/#crawler-config">资料来源 ↗</a></>}
      <a className="button" href="/#scrape">经典版任务管理 ↗</a>
    </div>
    <div className="organize-layout scrape-layout">
      <div className="scrape-form">
        <OrganizeForm />
        <p className="notice">有人工编辑的有效 NFO 时，请保持智能增量开启。关闭增量后，重新刮削可能替换人工资料。</p>
      </div>
      <ScrapeQueue />
    </div>
  </div>;
}
