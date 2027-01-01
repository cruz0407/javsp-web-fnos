import { useEffect, useRef, useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import {
  AlertTriangle, CircleSlash, LayoutGrid, List, RefreshCw, Search, ShieldAlert, Wrench,
} from 'lucide-react';
import { Link, useNavigate } from 'react-router-dom';
import { errorMessage, post } from '../../api';
import { FilmCover } from '../../film-cover';
import { useApi } from '../../query';
import { Button, Failure, State, filmRoute } from '../../ui';
import {
  compatCodecLabel, compatItemFilmId, compatMethodLabel, compatRiskSummary, compatStateLabel,
  compatTimeLabel, compatibilityPath, compatibilitySorts, filterRiskyCompatItems,
  riskyCompatItems, sortCompatItems, type CompatSort, type VideoCompatItem,
  type VideoCompatScan, type VideoCompatSnapshot,
} from '../../video-compat';
import { repairsPath, type RepairsSession } from '../../video-repair';
import { RepairDialog } from '../repair/RepairDialog';
import './compatibility.css';

type RescanResponse = { started: boolean; scan: VideoCompatScan };
type CompatView = 'grid' | 'list';

function SummaryCard({ tone, label, value, detail }: {
  tone?: 'danger' | 'warn'; label: string; value: number; detail: string;
}) {
  return <article className={`compat-stat${tone ? ` compat-stat-${tone}` : ''}`}>
    <span>{label}</span>
    <strong>{value}</strong>
    <small>{detail}</small>
  </article>;
}

function CompatItemCard({ item, repairEnabled, selected, onToggle, onRepair }: {
  item: VideoCompatItem; repairEnabled: boolean; selected: boolean;
  onToggle: (id: string) => void; onRepair: (id: string) => void;
}) {
  const title = item.title || item.dvdid || '未命名影片';
  const filmId = compatItemFilmId(item);
  const selectable = repairEnabled && filmId;
  const risk = item.risk;
  return <li className={`compat-card compat-item${risk ? ' compat-item-risk' : ''}${selected ? ' compat-card-selected' : ''}`}
    data-film-id={filmId || undefined} data-compat-state={item.state} data-selected={selected ? 'true' : undefined}>
    <div className="compat-poster">
      {filmId
        ? <Link to={filmRoute(filmId)} className="compat-poster-link" tabIndex={-1} aria-hidden="true">
          <FilmCover filmId={filmId} title={title} />
        </Link>
        : <FilmCover title={title} />}
      <div className="compat-poster-overlay">
        {selectable && <label className="compat-select" title="选择修复">
          <input type="checkbox" aria-label={`选择修复 ${title}`} checked={selected}
            onChange={() => onToggle(filmId)} />
          <span>选择</span>
        </label>}
        {risk
          ? <span className="compat-badge compat-badge-risk"><ShieldAlert size={12} aria-hidden />高风险</span>
          : item.state === 'ok' && item.missing_ctts
            ? <span className="compat-badge compat-badge-warn"><AlertTriangle size={12} aria-hidden />仅缺 ctts</span>
            : <span className="compat-badge compat-badge-muted"><CircleSlash size={12} aria-hidden />{compatStateLabel(item)}</span>}
      </div>
    </div>
    <div className="compat-card-body">
      <div className="compat-card-top">
        {item.dvdid && <span className="compat-code">{item.dvdid}</span>}
        <span className={`compat-status-text${risk ? ' compat-status-risk' : ''}`}>
          {risk ? '需修复' : item.state === 'ok' ? (item.missing_ctts ? '仅缺 ctts（非高风险）' : '未发现风险') : compatStateLabel(item)}
        </span>
      </div>
      <h3 className="compat-item-title">
        {filmId ? <Link to={filmRoute(filmId)}>{title}</Link> : <span>{title}</span>}
      </h3>
      <p className="compat-reason">{compatRiskSummary(item)}</p>
      <div className="chips compat-chips">
        {risk
          ? <span className="chip compat-chip-risk"><ShieldAlert size={13} aria-hidden />高风险：缺 ctts + B 帧</span>
          : <span className={`chip${item.state === 'ok' && item.missing_ctts ? ' warning' : ''}`}>
            {item.state === 'ok' ? (item.missing_ctts ? '缺 ctts 但无 B 帧' : '未发现风险') : compatStateLabel(item)}
          </span>}
        {item.state === 'ok' && item.has_b_frames && <span className="chip">检测到 B 帧</span>}
        {!risk && item.state === 'ok' && item.missing_ctts && <span className="chip">缺少 ctts</span>}
        {item.state === 'ok' && <span className="chip">{compatCodecLabel(item.video_codec)}</span>}
        {item.container && <span className="chip">{item.container.toUpperCase()}</span>}
      </div>
      <p className="compat-submeta">
        <span>{compatMethodLabel(item.detect_method)}</span>
        <span>检测于 {compatTimeLabel(item.checked_at)}</span>
      </p>
      {item.file_name && <p className="compat-filename"><span>文件</span><code>{item.file_name}</code></p>}
      {item.path && <details className="compat-details compat-path">
        <summary>路径与技术详情</summary>
        <dl className="compat-meta">
          <div><dt>容器</dt><dd>{item.container ? item.container.toUpperCase() : '未知'}</dd></div>
          <div><dt>编码</dt><dd>{compatCodecLabel(item.video_codec)}</dd></div>
          <div><dt>检测方式</dt><dd>{compatMethodLabel(item.detect_method)}</dd></div>
          <div className="compat-path-full"><dt>路径</dt><dd><code>{item.path}</code></dd></div>
        </dl>
      </details>}
      <div className="compat-card-actions">
        {filmId && <Link className="button" to={filmRoute(filmId)}>查看影片</Link>}
        {risk && repairEnabled && filmId && <Button className="primary" onClick={() => onRepair(filmId)}>
          <Wrench size={14} aria-hidden />无损修复
        </Button>}
      </div>
      {risk && !filmId && repairEnabled && <p className="repair-note">该条目缺少影片 ID，无法发起修复。</p>}
    </div>
  </li>;
}

export function VideoCompatibilityPanel({ admin, focusFilmId }: { admin: boolean; focusFilmId?: string }) {
  const navigate = useNavigate();
  const snapshot = useApi<VideoCompatSnapshot>(compatibilityPath,
    value => value?.scan?.running ? 1000 : false);
  const [query, setQuery] = useState('');
  const [sort, setSort] = useState<CompatSort>('risk');
  const [view, setView] = useState<CompatView>('grid');
  const [message, setMessage] = useState('');
  const [selected, setSelected] = useState<string[]>([]);
  const [dialogFilmIds, setDialogFilmIds] = useState<string[] | null>(null);
  const appliedFocus = useRef(false);
  const repairs = useApi<RepairsSession>(admin ? repairsPath : null);
  const repairAvailable = admin && repairs.isSuccess && repairs.data?.available === true;
  const repairEnabled = repairAvailable && repairs.data?.policy?.enabled === true;
  const toggleSelected = (id: string) => setSelected(current => current.includes(id) ? current.filter(value => value !== id) : [...current, id]);
  const rescan = useMutation({
    mutationFn: () => post<RescanResponse>(`${compatibilityPath}/rescan`, { force: true }),
    onSuccess: data => {
      setMessage(data.started ? '已开始后台重新扫描，完成后自动更新。' : '后台扫描已在进行中，完成后自动更新。');
      void snapshot.refetch();
    },
  });

  useEffect(() => {
    if (!focusFilmId || appliedFocus.current || !repairEnabled || !snapshot.data) return;
    const match = riskyCompatItems(snapshot.data)
      .find(item => item.film_id === focusFilmId || item.film_ids?.includes(focusFilmId));
    const id = match ? compatItemFilmId(match) : '';
    if (!id) return;
    appliedFocus.current = true;
    setSelected(current => current.includes(id) ? current : [id, ...current]);
  }, [focusFilmId, repairEnabled, snapshot.data]);

  const data = snapshot.data;
  if (snapshot.isPending) return <div className="compat-panel compat-panel-loading">
    <State mode="loading" title="正在读取播放兼容性检测结果" detail="只读取后台检测缓存，不会扫描或修改视频。" />
  </div>;
  if (!data) return <div className="compat-panel">
    <Failure title="播放兼容性检测结果加载失败" error={snapshot.error} retry={() => void snapshot.refetch()} />
  </div>;
  if (!data.summary || !data.scan) {
    return <div className="compat-panel"><Failure title="播放兼容性检测结果格式异常" error={new Error('服务返回的数据不完整')}
      retry={() => void snapshot.refetch()} /></div>;
  }

  const { summary, scan } = data;
  const risky = riskyCompatItems(data);
  const filtered = sortCompatItems(filterRiskyCompatItems(data.items, query), sort);
  const riskySelectable = risky.filter(item => compatItemFilmId(item));
  const selectableIds = riskySelectable.map(compatItemFilmId);
  const selectedValid = selected.filter(id => selectableIds.includes(id));
  const allSelected = riskySelectable.length > 0 && selectedValid.length === riskySelectable.length;
  const percent = scan.total > 0 ? Math.min(100, Math.round(scan.checked / scan.total * 100)) : 0;

  let listBody;
  if (filtered.length > 0) {
    listBody = <ul className="compat-list" data-view={view}>
      {filtered.map((item, index) => {
        const filmId = compatItemFilmId(item);
        return <CompatItemCard key={`${filmId || item.dvdid || 'row'}-${item.checked_at}-${index}`} item={item}
          repairEnabled={repairEnabled} selected={Boolean(filmId && selectedValid.includes(filmId))}
          onToggle={toggleSelected} onRepair={id => setDialogFilmIds([id])} />;
      })}
    </ul>;
  } else if (query.trim() && risky.length > 0) {
    listBody = <State title="没有匹配的高风险影片" detail={`没有片名或番号包含“${query.trim()}”的高风险视频。`}>
      <Button onClick={() => setQuery('')}>清除搜索</Button>
    </State>;
  } else if (scan.running && risky.length === 0) {
    listBody = <State mode="loading" title="正在后台扫描已索引的视频"
      detail={`已检查 ${scan.checked}/${scan.total} 个视频文件，页面会自动更新。`} />;
  } else if (summary.risky === 0 && summary.total > 0) {
    listBody = <State title="未发现高风险视频"
      detail="当前没有“缺少 ctts 且检测到 B 帧”的高风险视频；本清单只展示该类型。">
      <Button onClick={() => void snapshot.refetch()}>刷新状态</Button>
    </State>;
  } else if (summary.total === 0) {
    listBody = <State title="还没有可检测的视频"
      detail="媒体库中尚未索引或关联视频文件；新入库的视频会在后台自动检测，发现高风险后会出现在这里。">
      <Button onClick={() => void snapshot.refetch()}>刷新状态</Button>
    </State>;
  } else {
    listBody = <State title="点选高风险影片开始修复"
      detail="当前筛选条件下没有可显示的高风险影片；可清除搜索或稍后刷新检测结果。">
      <Button onClick={() => { setQuery(''); void snapshot.refetch(); }}>刷新清单</Button>
    </State>;
  }

  return <section className="compat-panel compat-section" aria-label="播放兼容性清单" id="compatibility-list">
    <div className="compat-section-head">
      <div className="compat-section-title">
        <h2>高风险影片清单</h2>
        <p>{admin
          ? '只展示「缺少 ctts + B 帧」的高风险影片；按封面与片名确认影片，勾选后预检并无损修复。'
          : '只读清单：只展示「缺少 ctts + B 帧」的高风险影片；封面与片名用于确认影片，修复与重新扫描仅管理员可用。'}</p>
      </div>
      <div className="compat-actions">
        {admin
          ? <Button className="primary compat-rescan" onClick={() => rescan.mutate()} disabled={rescan.isPending || scan.running}>
            <RefreshCw size={15} aria-hidden />{scan.running ? '扫描中…' : rescan.isPending ? '正在启动…' : '重新扫描'}
          </Button>
          : <p className="compat-note compat-readonly-note">只读清单，来自最近一次后台检测；重新扫描与修复仅管理员可操作。</p>}
      </div>
    </div>

    <div className="compat-summary" aria-label="高风险检测摘要">
      <SummaryCard tone={summary.risky > 0 ? 'danger' : undefined} label="高风险" value={summary.risky}
        detail="缺 ctts + B 帧，直连播放可能抽搐" />
      <SummaryCard label="已检测视频" value={summary.total} detail="来自已索引/已关联的媒体库视频；此处只列高风险" />
    </div>

    {scan.running && <div className="notice compat-progress" role="status">
      <div className="compat-progress-head">
        <span>正在后台扫描… {scan.checked}/{scan.total}</span>
        <span>{percent}%</span>
      </div>
      <progress value={scan.checked} max={Math.max(scan.total, 1)} aria-label="播放兼容性扫描进度" />
    </div>}
    {scan.error && <p className="error-text" role="alert">扫描失败：{scan.error}</p>}
    {snapshot.isError && <div className="notice" role="alert">刷新检测结果失败：{errorMessage(snapshot.error)}
      <Button onClick={() => void snapshot.refetch()}>重试</Button></div>}
    {rescan.isError && <p className="error-text" role="alert">重新扫描失败：{errorMessage(rescan.error)}</p>}

    {repairEnabled && riskySelectable.length > 0 && <div className="repair-selection-bar repair-card" aria-label="批量无损修复选择">
      <div className="compat-selection-info">
        <label className="compat-select-all"><input type="checkbox" checked={allSelected}
          onChange={event => setSelected(event.target.checked ? selectableIds : [])} />
          全选高风险 ({riskySelectable.length})</label>
        <span className="compat-selected-count" role="status">已选 {selectedValid.length} 个</span>
      </div>
      <div className="compat-selection-actions">
        <Button className="primary" disabled={selectedValid.length === 0} onClick={() => setDialogFilmIds(selectedValid)}>
          <Wrench size={14} aria-hidden />预检并无损修复所选 ({selectedValid.length})
        </Button>
        <span className="repair-note">预检后可在确认框按精确帧率核对；只对高风险项生效。</span>
      </div>
    </div>}

    <div className="compat-controls">
      <div className="compat-search-wrap">
        <label className="search-box compat-search">
          <Search size={15} aria-hidden />
          <input type="search" aria-label="搜索高风险影片" placeholder="搜索片名或番号" value={query}
            onChange={event => setQuery(event.target.value)} maxLength={120} />
        </label>
        <label className="sort-control"><span className="sr-only">高风险清单排序</span>
          <select value={sort} onChange={event => setSort(event.target.value as CompatSort)} aria-label="高风险清单排序">
            {compatibilitySorts.map(option => <option key={option.key} value={option.key}>{option.label}</option>)}
          </select>
        </label>
      </div>
      <div className="segments compat-view-toggle" role="group" aria-label="清单视图">
        <Button aria-pressed={view === 'grid'} onClick={() => setView('grid')}><LayoutGrid size={15} aria-hidden />封面</Button>
        <Button aria-pressed={view === 'list'} onClick={() => setView('list')}><List size={15} aria-hidden />列表</Button>
      </div>
    </div>

    {listBody}

    {message && <p className="compat-note" role="status">{message}</p>}

    <details className="compat-method">
      <summary>检测方式与判定说明</summary>
      <p>只检测媒体库已索引或媒体连接已关联的视频文件，不扫描任意目录。读取 MP4/MOV 的 moov/stbl：只有视频轨缺少 ctts 且检测到 B 帧时才标为高风险并显示在本清单。</p>
      <p>B 帧判断优先解析 H.264 SPS VUI 的 max_num_reorder_frames / HEVC SPS 的 sps_max_num_reorder_pics，必要时扫描样本切片的 slice_type 复核；非 MP4/MOV、分片 MP4、不支持的编码、损坏或不可读文件不会被误标为高风险。</p>
      <p>结果按“路径 + 文件大小 + mtime”缓存，重扫时未变化的文件复用缓存；普通用户看不到真实文件路径，只有管理员可见。</p>
    </details>
    {dialogFilmIds && <RepairDialog filmIds={dialogFilmIds}
      onClose={() => setDialogFilmIds(null)}
      onCreated={batchId => { setDialogFilmIds(null); setSelected([]); navigate(`/repairs?batch=${encodeURIComponent(batchId)}`); }} />}
  </section>;
}
