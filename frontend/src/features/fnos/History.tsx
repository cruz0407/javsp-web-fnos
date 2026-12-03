import { useEffect, useRef, useState } from 'react';
import { useApi } from '../../query';
import { Button, Failure, State } from '../../ui';
import { bridgeHistoryPath, bridgeLogsPath } from './api';
import { bridgeTime, runSummary, selectedRun } from './model';
import type { BridgeRun } from './model';

function exportRun(run: BridgeRun) {
  const url = URL.createObjectURL(new Blob([JSON.stringify(run, null, 2)], { type: 'application/json' }));
  const link = document.createElement('a');
  link.href = url;
  link.download = `fnos-sync-${run.id || 'latest'}.json`;
  link.click();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function BridgeHistory({ latest, zone }: { latest: BridgeRun | null; zone: string }) {
  const history = useApi<{ runs: BridgeRun[] }>(bridgeHistoryPath);
  const [selection, setSelection] = useState('');
  const [filter, setFilter] = useState('');
  const runs = history.data?.runs ?? [];
  const run = selectedRun(selection, runs, latest);
  const results = run?.results ?? [];
  const visible = filter ? results.filter(item => item.status === filter || (filter === '失败' && item.status !== '完成' && item.status !== '跳过')) : results;
  return <section className="panel" aria-labelledby="fnos-history-title">
    <div className="fnos-heading"><div><h2 id="fnos-history-title">同步记录与结果</h2>
      <p>{run ? runSummary(run) : '尚未执行'}</p></div>
      <Button disabled={!run} onClick={() => { if (run) exportRun(run); }}>导出当前结果</Button></div>
    {history.isError ? <Failure title="同步历史读取失败" error={history.error} retry={history.refetch} /> : history.isPending && <p role="status">正在读取同步历史…</p>}
    <div className="fnos-fields">
      <label>执行记录<select value={runs.some(item => item.id === selection) ? selection : ''} onChange={event => setSelection(event.target.value)}>
        <option value="">最新一次结果</option>
        {runs.map(item => <option key={item.id} value={item.id}>
          {item.finished_at ? `${bridgeTime(item.finished_at, zone)} · ` : ''}{runSummary(item)}
        </option>)}
      </select></label>
      <label>显示<select value={filter} onChange={event => setFilter(event.target.value)}>
        <option value="">全部结果</option><option value="失败">仅失败</option><option value="跳过">仅跳过</option>
      </select></label>
    </div>
    {run?.error && <p className="error-text" role="alert">{run.error}</p>}
    {visible.length ? <ul className="fnos-list">{visible.map((item, index) => <li key={`${item.name}-${index}`}>
      <div className="fnos-heading"><strong>{item.name}</strong><span className={`chip${item.status !== '完成' && item.status !== '跳过' ? ' warning' : ''}`}>{item.status}</span></div>
      <p>{item.detail}</p>
    </li>)}</ul> : <p>{!run ? '还没有同步记录。可以先试运行查看匹配关系。' : filter ? '没有符合筛选条件的记录。' : '本次没有匹配结果。'}</p>}
    {!!run?.results_total && run.results_total > results.length && <p>本次共 {run.results_total} 条结果，历史保留前 {results.length} 条。</p>}
    <p><small>最近 20 次执行，每次最多保留 200 条明细。若条目未找到，先在飞牛影视扫描对应目录。</small></p>
  </section>;
}

export function BridgeLogs({ busy }: { busy: boolean }) {
  const logs = useApi<{ logs: string[] }>(bridgeLogsPath, () => busy ? 1200 : 10000);
  const box = useRef<HTMLPreElement>(null);
  const follow = useRef(true);
  const content = logs.data?.logs.join('\n');
  useEffect(() => {
    const element = box.current;
    if (element && follow.current) element.scrollTop = element.scrollHeight;
  }, [content]);
  return <section className="panel" aria-labelledby="fnos-logs-title">
    <div className="fnos-heading"><div><h2 id="fnos-logs-title">运行日志</h2><p>最近 200 行，滚动到底部可继续跟随。</p></div>
      <Button disabled={logs.isFetching} onClick={() => void logs.refetch()}>刷新日志</Button></div>
    {logs.isError && <Failure title="日志读取失败" error={logs.error} retry={logs.refetch} />}
    {logs.isPending ? <State mode="loading" title="正在读取日志" /> : content ? <pre ref={box} className="fnos-logs" aria-label="飞牛同步日志" tabIndex={0}
      onScroll={event => { const element = event.currentTarget; follow.current = element.scrollHeight - element.scrollTop - element.clientHeight < 48; }}>{content}</pre> :
      !logs.isError && <p>暂无日志。</p>}
  </section>;
}
