import { useEffect, useRef, useState } from 'react';
import { Download, FileText, RotateCcw, SlidersHorizontal } from 'lucide-react';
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

const completed = (status: string) => status === '完成' || status === '跳过';

type Props = {
  latest: BridgeRun | null;
  zone: string;
  canRetry: boolean;
  onRetry: () => void;
  onSettings: () => void;
  onLogs: () => void;
};

export function BridgeResults({ latest, zone, canRetry, onRetry, onSettings, onLogs }: Props) {
  const history = useApi<{ runs: BridgeRun[] }>(bridgeHistoryPath);
  const [selection, setSelection] = useState('');
  const [filter, setFilter] = useState('');
  const runs = history.data?.runs ?? [];
  const run = selectedRun(selection, runs, latest);
  const results = run?.results ?? [];
  const visible = filter ? results.filter(item => item.status === filter || (filter === '失败' && !completed(item.status))) : results;
  return <section className="panel fnos-results" aria-labelledby="fnos-results-title">
    <div className="section-heading fnos-results-heading">
      <div><h2 id="fnos-results-title">最近结果</h2>
        <p>{run ? runSummary(run) : '尚未执行'}{run?.finished_at ? ` · ${bridgeTime(run.finished_at, zone)}` : ''}</p></div>
      <div className="actions">
        <Button disabled={!run} onClick={() => { if (run) exportRun(run); }}><Download size={15} aria-hidden />导出结果</Button>
        <Button onClick={onLogs}><FileText size={15} aria-hidden />查看日志</Button>
      </div>
    </div>
    {run?.error && <div className="fnos-failure" role="alert">
      <strong>上次同步失败</strong>
      <p>{run.error}</p>
      <div className="actions">
        <Button className="primary" disabled={!canRetry} onClick={onRetry}><RotateCcw size={15} aria-hidden />重试同步</Button>
        <Button onClick={onSettings}><SlidersHorizontal size={15} aria-hidden />检查设置</Button>
        <Button onClick={onLogs}><FileText size={15} aria-hidden />打开日志</Button>
      </div>
    </div>}
    {run && (!run.error || results.length > 0) && <div className="fnos-result-stats" aria-label="本次结果统计">
      <div className="fnos-result-stat"><span>{run.dry_run ? '预计更新' : '已更新'}</span><strong>{run.updated ?? 0}</strong></div>
      <div className="fnos-result-stat"><span>跳过</span><strong>{run.skipped ?? 0}</strong></div>
      <div className="fnos-result-stat"><span>失败</span><strong>{run.failed ?? 0}</strong></div>
    </div>}
    {history.isError ? <Failure title="同步历史读取失败" error={history.error} retry={history.refetch} />
      : history.isPending && !run ? <State mode="loading" title="正在读取同步历史" /> : null}
    {run ? <>
      <div className="fnos-result-toolbar">
        <label>执行记录<select value={runs.some(item => item.id === selection) ? selection : ''} onChange={event => setSelection(event.target.value)}>
          <option value="">最新一次结果</option>
          {runs.map(item => <option key={item.id} value={item.id}>
            {item.finished_at ? `${bridgeTime(item.finished_at, zone)} · ` : ''}{item.dry_run ? '试运行' : '正式同步'} · 更新 {item.updated ?? 0} / 失败 {item.failed ?? 0}
          </option>)}
        </select></label>
        <label>显示<select value={filter} onChange={event => setFilter(event.target.value)}>
          <option value="">全部结果</option><option value="失败">仅失败</option><option value="跳过">仅跳过</option>
        </select></label>
      </div>
      {visible.length ? <ul className="fnos-result-list" aria-label="同步结果">{visible.map((item, index) => <li key={`${item.name}-${index}`}>
        <div className="fnos-result-head"><strong>{item.name}</strong><span className={`chip${completed(item.status) ? '' : ' warning'}`}>{item.status}</span></div>
        <p>{item.detail}</p>
      </li>)}</ul> : <p className="fnos-empty">{filter ? '没有符合筛选条件的记录。' : run.error ? '本次执行在产生条目结果前中断；请按错误检查点处理后重试。' : '本次没有匹配结果。'}</p>}
      {!!run.results_total && run.results_total > results.length && <p className="fnos-note">本次共 {run.results_total} 条结果，历史明细保留前 {results.length} 条；完整处理计数见上方。</p>}
    </> : !history.isPending && !history.isError && <p className="fnos-empty">还没有同步记录。可以先试运行查看匹配关系。</p>}
    <p className="fnos-note">保留最近 20 次执行，每次最多 200 条明细。若条目未找到，先在飞牛影视扫描对应目录。</p>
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
  return <section className="fnos-log-view" aria-labelledby="fnos-logs-title">
    <div className="fnos-heading"><div><h2 id="fnos-logs-title">运行日志</h2><p>最近 200 行，滚动到底部可继续跟随。</p></div>
      <Button disabled={logs.isFetching} onClick={() => void logs.refetch()}>刷新日志</Button></div>
    {logs.isError && <Failure title="日志读取失败" error={logs.error} retry={logs.refetch} />}
    {logs.isPending ? <State mode="loading" title="正在读取日志" /> : content ? <pre ref={box} className="fnos-logs" aria-label="飞牛同步日志" tabIndex={0}
      onScroll={event => { const element = event.currentTarget; follow.current = element.scrollHeight - element.scrollTop - element.clientHeight < 48; }}>{content}</pre> :
      !logs.isError && <p>暂无日志。</p>}
  </section>;
}
