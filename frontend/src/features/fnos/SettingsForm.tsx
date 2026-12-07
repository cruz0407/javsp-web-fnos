import type { FormEvent } from 'react';
import { RefreshCw } from 'lucide-react';
import { Button } from '../../ui';
import type { BridgeSettings, BridgeStatus, SettingsDraft } from './model';

const schedules = [
  ['5 2 * * *', '每天 02:05'],
  ['0 */6 * * *', '每 6 小时'],
  ['*/30 * * * *', '每 30 分钟'],
];

const writeOptions = [
  ['backup_db', '写库前备份数据库'], ['overwrite', '覆盖飞牛已有资料'],
  ['sync_artwork', '同步本地封面与背景图'], ['sync_subtitles', '同步外挂字幕'],
  ['download_actor_images', '下载演员头像'],
] as const;

type PathCheck = BridgeStatus['preflight']['trim_db'];

function CheckChip({ check }: { check: PathCheck }) {
  return <span className={`chip${check.exists ? '' : ' warning'}`}>{check.exists ? '已找到' : '未找到'}</span>;
}

type Props = {
  draft: SettingsDraft;
  dirty: boolean;
  pending: boolean;
  syncing: boolean;
  saved: BridgeSettings;
  preflight: BridgeStatus['preflight'];
  checking: boolean;
  check: () => void;
  change: <K extends keyof SettingsDraft>(key: K, value: SettingsDraft[K]) => void;
  submit: (event: FormEvent<HTMLFormElement>) => void;
  discard: () => void;
};

export function BridgeSettingsForm({ draft, dirty, pending, syncing, saved, preflight, checking, check, change, submit, discard }: Props) {
  return <form className="fnos-settings" aria-label="同步设置" onSubmit={submit}>
    <fieldset disabled={pending}>
      <section className="panel">
        <div className="fnos-section-head"><div><h2>路径配置与检查</h2>
          <p>检查结果对应已保存的设置；修改路径后保存，再刷新检查。</p></div>
          <Button disabled={checking} onClick={check}><RefreshCw size={15} aria-hidden />{checking ? '检查中…' : '重新检查'}</Button></div>
        {dirty && <p className="fnos-note">有未保存的修改；下面的检查结果仍对应上次保存的设置。</p>}
        <div className="fnos-fields">
          <div className="fnos-field-block">
            <label>媒体目录<textarea rows={3} required value={draft.media_dirs} onChange={event => change('media_dirs', event.target.value)} placeholder="/video" />
              <small>填写服务端路径，每行一个目录。</small></label>
            <div className="fnos-saved-check">
              <small>已保存媒体目录的就地检查</small>
              {preflight.media_dirs.length ? <ul>{preflight.media_dirs.map((item, index) => <li key={`${item.path}-${index}`}>
                <code>{item.path}</code><CheckChip check={item} />
              </li>)}</ul> : <p>尚未配置媒体目录。</p>}
            </div>
          </div>
          <div className="fnos-field-block">
            <label>容器路径 → NAS 路径<textarea rows={3} value={draft.path_map} onChange={event => change('path_map', event.target.value)} placeholder="/video=/vol1/1000/飞牛影视" />
              <small>每行一组路径，使用「容器路径=NAS 路径」格式。</small></label>
            <details className="fnos-saved-check"><summary>当前保存的路径映射</summary>
              {Object.entries(saved.path_map).length ? <ul>{Object.entries(saved.path_map).map(([from, to]) => <li key={from}>
                <code>{from}</code><span aria-hidden="true">→</span><code>{to}</code>
              </li>)}</ul> : <p>尚未配置路径映射。</p>}
            </details>
          </div>
        </div>
        <div className="fnos-fields">
          <label>飞牛影视数据库<input required value={draft.trim_db} onChange={event => change('trim_db', event.target.value)} />
            <small className="fnos-inline-result"><span>已保存：<code>{preflight.trim_db.path || '尚未配置'}</code></span><CheckChip check={preflight.trim_db} /></small></label>
          <label>飞牛影视图片目录<input required value={draft.trim_img_dir} onChange={event => change('trim_img_dir', event.target.value)} />
            <small className="fnos-inline-result"><span>已保存：<code>{preflight.trim_img_dir.path || '尚未配置'}</code></span><CheckChip check={preflight.trim_img_dir} /></small></label>
        </div>
      </section>
      <section className="panel">
        <div className="fnos-section-head"><div><h2>自动同步</h2>
          <p>开关只控制飞牛入库；按目录自动刮削仍在「整理与刮削 → 定时同步」。</p></div></div>
        <div className="fnos-checks">
          <label className="check"><input type="checkbox" checked={draft.auto_sync_after_scrape} onChange={event => change('auto_sync_after_scrape', event.target.checked)} />刮削成功后自动同步</label>
          <label className="check"><input type="checkbox" checked={draft.enabled} onChange={event => change('enabled', event.target.checked)} />启用飞牛定时同步</label>
        </div>
        <div className="fnos-fields">
          <label>定时规则（cron，5 段）<input required value={draft.cron} onChange={event => change('cron', event.target.value)} />
            <small>按 Asia/Shanghai 执行；只触发飞牛入库，不创建刮削任务。</small></label>
          <label>常用时间<select value={schedules.some(([cron]) => draft.cron === cron) ? draft.cron : ''} onChange={event => change('cron', event.target.value)}>
            <option value="" disabled>自定义</option>
            {schedules.map(([cron, label]) => <option key={cron} value={cron}>{label}</option>)}
          </select></label>
          <label>定时同步范围<select value={draft.schedule_mode} onChange={event => change('schedule_mode', event.target.value as 'incremental' | 'full')}>
            <option value="incremental">增量（默认，仅处理变更与待重试）</option>
            <option value="full">全库（每次遍历所有媒体目录）</option>
          </select>
            <small>手动「立即同步」默认也是增量；全库只在首次建立基线、重建或明确点击「全库同步」时执行。</small></label>
        </div>
      </section>
      <section className="panel">
        <div className="fnos-section-head"><div><h2>缺失简介补抓</h2>
          <p>文件未变化但 JavSP NFO 缺少简介时，增量同步会复用 DMM/FANZA 抓取与预设翻译梯队补抓，只写简介并同步到飞牛影视。</p></div></div>
        <div className="fnos-checks">
          <label className="check"><input type="checkbox" checked={draft.plot_backfill_enabled} onChange={event => change('plot_backfill_enabled', event.target.checked)} />NFO 缺少简介时自动补抓</label>
        </div>
        <div className="fnos-fields">
          <label>每批补抓上限（部）<input required type="number" min={1} max={200} value={draft.plot_backfill_limit} onChange={event => change('plot_backfill_limit', Number(event.target.value))} />
            <small>只统计 NFO 的 plot 和 outline 都为空、且番号可识别的影片；不会覆盖已有或人工简介。</small></label>
          <label>单条超时（秒）<input required type="number" min={5} max={300} value={draft.plot_backfill_timeout} onChange={event => change('plot_backfill_timeout', Number(event.target.value))} />
            <small>超时、抓取或翻译失败会记录原因并继续其余影片，下次增量可重试。</small></label>
        </div>
      </section>
      <section className="panel">
        <h2>写入与图片</h2>
        <div className="fnos-fields">{writeOptions.map(([key, label]) => <label className="check" key={key}>
          <input type="checkbox" checked={draft[key]} onChange={event => change(key, event.target.checked)} />{label}
        </label>)}</div>
        <p>外挂字幕使用视频同目录下的同名 SRT 和 ASS。覆盖已开启时，手动编辑的飞牛资料可能被改写。</p>
        <details><summary>图片下载选项</summary><div className="fnos-fields">
          <label>下载超时（秒）<input required type="number" min={1} max={600} value={draft.http_timeout} onChange={event => change('http_timeout', event.target.value)} /></label>
          <label>图片代理（可留空）<input value={draft.proxy} onChange={event => change('proxy', event.target.value)} placeholder="http://192.168.1.2:7890" /></label>
        </div></details>
      </section>
    </fieldset>
    <div className="actions fnos-actions">
      <Button type="submit" className="primary" disabled={!dirty || pending || syncing}>{pending ? '正在保存…' : '保存同步设置'}</Button>
      {dirty && <Button disabled={pending} onClick={discard}>放弃修改</Button>}
    </div>
  </form>;
}
