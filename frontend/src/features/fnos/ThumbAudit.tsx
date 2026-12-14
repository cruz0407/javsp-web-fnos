import { AlertTriangle, LoaderCircle, RotateCcw } from 'lucide-react';
import { Button } from '../../ui';
import type { Round } from './status';
import { thumbAuditView } from './thumb-audit';
import type { BridgeWithThumbAudit } from './thumb-audit';
import './thumb-audit.css';

export function ThumbAudit({ data, round, busy, canRetry, onRetry }: {
  data: BridgeWithThumbAudit;
  round: Round | null;
  busy: boolean;
  canRetry: boolean;
  onRetry: () => void;
}) {
  const view = thumbAuditView(data, round, busy);
  const { result, counts, categories, items = [] } = view;
  const retryDisabled = busy || !canRetry;
  const showSummary = view.kind === 'result' && result && !view.undetectable && !result.error && !result.disabled;
  const showCounts = view.kind === 'result' && counts && categories;

  return <section className="panel fnos-thumb-audit" aria-labelledby="fnos-thumb-audit-title" aria-busy={busy}>
    <div className="fnos-status-head fnos-thumb-head">
      <div>
        <h2 id="fnos-thumb-audit-title">缩略图巡检</h2>
        <p>同步时自动比对飞牛 400px 展示图与当前封面，只刷新确证旧图；结果只显示本轮，不沿用上次。</p>
      </div>
      <span className={`chip fnos-state-chip fnos-thumb-state ${view.state.tone}`}>{view.state.label}</span>
    </div>

    {view.undetectable && <div className="fnos-blocker fnos-thumb-blocker" role="alert">
      <AlertTriangle size={17} aria-hidden />
      <div>
        <strong>当前环境无法检测旧缩略图</strong>
        {view.detail && <p>{view.detail}</p>}
        {view.checkedPaths.length > 0 && <p>检查路径：{view.checkedPaths.map(item => `${item.path}（${item.exists ? '已挂载' : '未找到'}）`).join('、')}</p>}
        <p>需要配置以下接口或只读缓存挂载后重新同步：</p>
        <ul className="fnos-thumb-needs">
          <li><span>接口</span>{view.requirements.api}</li>
          <li><span>只读缓存挂载</span>{view.requirements.cache_mount}</li>
        </ul>
      </div>
    </div>}

    {view.kind === 'running' && <div className="fnos-thumb-running" role="status">
      <LoaderCircle className="fnos-spin" size={17} aria-hidden />
      <span>{view.state.headline}</span>
    </div>}

    {view.kind !== 'running' && view.kind !== 'result' && !view.undetectable && view.state.headline && (
      <p className="fnos-note">{view.state.headline}</p>
    )}

    {showCounts && <>
      <dl className="fnos-thumb-counts" aria-label="本轮巡检结果">
        <div><dt>检测数</dt><dd>{counts.checked}</dd></div>
        <div><dt>确认旧图</dt><dd>{counts.detected}</dd></div>
        <div><dt>已刷新</dt><dd>{counts.refreshed}</dd></div>
        <div><dt>失败</dt><dd>{counts.failed}</dd></div>
        <div><dt>未能验证</dt><dd>{counts.unverified}</dd></div>
      </dl>
      <dl className="fnos-thumb-breakdown" aria-label="巡检结果分类">
        <div><dt>正常压缩</dt><dd>{categories.normal_compression}</dd></div>
        <div><dt>无权限</dt><dd>{categories.permission_denied}</dd></div>
        <div><dt>不可读</dt><dd>{categories.unreadable}</dd></div>
        <div><dt>并发跳过</dt><dd>{categories.concurrent_skip}</dd></div>
      </dl>
    </>}

    {showSummary && <p className={view.state.success ? 'notice fnos-thumb-summary' : 'fnos-thumb-summary'} role="status">
      {view.state.headline}
    </p>}

    {view.kind === 'result' && result?.error && <div className="fnos-failure" role="alert">
      <strong>{view.state.label}</strong>
      <p>{view.state.headline}</p>
    </div>}

    {view.kind === 'result' && result?.disabled && <p className="fnos-note">{view.state.headline}</p>}

    {view.kind === 'result' && result && !view.undetectable && !result.disabled && counts && counts.protected > 0 && (
      <p className="fnos-note">另有 {counts.protected} 张外部/手动海报已跳过，不参与刷新。</p>
    )}

    {view.state.canRetry && <div className="actions fnos-thumb-actions">
      <Button disabled={retryDisabled} onClick={onRetry}
        title={retryDisabled ? (busy ? '同步/巡检正在进行，完成前不能重复提交' : '当前不能启动同步') : '再次同步并重试失败条目'}>
        <RotateCcw size={15} aria-hidden />重试同步
      </Button>
      {busy && <span className="fnos-note">巡检/刷新正在进行，完成前不能重复提交。</span>}
    </div>}

    {view.kind === 'result' && items.length > 0 && <details className="fnos-record-logs fnos-thumb-items">
      <summary>本轮明细（{items.length} 条）</summary>
      <ul className="fnos-result-list" aria-label="缩略图巡检明细">
        {items.map((item, index) => <li key={`${item.guid ?? item.key ?? item.name ?? item.status}-${index}`}>
          <div className="fnos-result-head">
            <strong>{item.name || item.guid || '未命名影片'}</strong>
            <span className={`chip${item.categoryLabel === '失败' || item.categoryLabel === '未能验证' ? ' warning' : ''}`}>
              {item.categoryLabel}
            </span>
          </div>
          {item.reason && <p>{item.reason}</p>}
        </li>)}
      </ul>
    </details>}

    <p className="fnos-note">巡检与定向刷新随同步执行；进行中不能重复提交。失败条目会在下次同步自动重试（最多 3 次）。</p>
  </section>;
}
