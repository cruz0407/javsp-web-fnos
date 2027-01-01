import { useEffect, useRef, useState } from 'react';
import { AlertTriangle, ShieldCheck, Wrench, X } from 'lucide-react';
import { errorMessage, request } from '../../api';
import { Button, State } from '../../ui';
import {
  eligibleBytes, eligibleItems, formatBytes, groupPreviewRatesByDisplay, newRequestId,
  repairBatchesPath, repairConfirmationFields, repairConsentText, repairDefaultNotice,
  repairPreviewPath, repairRetainNotice, skippedItems, type RepairPreview,
} from '../../video-repair';
import './repair.css';

type BatchResponse = { batch_id: string; jobs: { id: string; film_id: string; status: string; code?: string }[] };

export function RepairDialog({ filmIds, filmLabels, onClose, onCreated }: {
  filmIds: string[];
  filmLabels?: Record<string, string>;
  onClose: () => void;
  onCreated: (batchId: string) => void;
}) {
  const [preview, setPreview] = useState<RepairPreview | null>(null);
  const [loadError, setLoadError] = useState<unknown>(null);
  const [loading, setLoading] = useState(true);
  const [confirmed, setConfirmed] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<unknown>(null);
  const requestId = useRef(newRequestId());
  const previousFocus = useRef<Element | null>(null);

  const loadPreview = () => {
    setLoading(true);
    setLoadError(null);
    request<RepairPreview>(repairPreviewPath, { method: 'POST', data: { film_ids: filmIds, order: 'selected' } })
      .then(data => setPreview(data))
      .catch(error => setLoadError(error))
      .finally(() => setLoading(false));
  };

  useEffect(() => {
    previousFocus.current = document.activeElement;
    loadPreview();
    const onKey = (event: KeyboardEvent) => { if (event.key === 'Escape' && !submitting) onClose(); };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
      if (previousFocus.current instanceof HTMLElement) previousFocus.current.focus();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const eligible = eligibleItems(preview);
  const skipped = skippedItems(preview);
  const rateGroups = groupPreviewRatesByDisplay(preview?.items || []);
  const sourceBytes = eligibleBytes(preview?.items || []);
  const autoDelete = preview?.auto_delete_verified_backup === true;
  const requirePlayback = preview?.require_playback === true;
  const canSubmit = Boolean(preview && eligible.length > 0 && confirmed && !submitting);
  const spaceShort = Boolean(preview && preview.required_bytes > preview.available_bytes);

  const summaryBits = preview ? [
    `可修复 ${eligible.length} 个`,
    `源 ${formatBytes(sourceBytes)}`,
    `峰值 ${formatBytes(preview.required_bytes)}`,
    `可用 ${formatBytes(preview.available_bytes)}`,
    ...(skipped.length > 0 ? [`跳过 ${skipped.length} 个`] : []),
    ...(preview.retained_bytes > 0 ? [`已保留 ${formatBytes(preview.retained_bytes)}`] : []),
  ] : [];

  function submit() {
    if (!preview || !canSubmit) return;
    const confirmations = repairConfirmationFields(confirmed, autoDelete);
    setSubmitting(true);
    setSubmitError(null);
    request<BatchResponse>(repairBatchesPath, {
      method: 'POST',
      data: {
        request_id: requestId.current,
        preview_id: preview.preview_id,
        film_ids: eligible.map(item => item.film_id),
        order: 'selected',
        schedule: 'now',
        confirm_backup: confirmations.confirm_backup,
        confirm_stopped: confirmations.confirm_stopped,
        confirm_auto_delete: confirmations.confirm_auto_delete,
        policy_version: preview.policy_version,
      },
    }).then(result => {
      if (result?.batch_id) onCreated(result.batch_id);
      else setSubmitError(new Error('服务未返回批次信息'));
    }).catch(error => setSubmitError(error)).finally(() => setSubmitting(false));
  }

  return <div className="repair-dialog-backdrop" onClick={event => { if (event.target === event.currentTarget && !submitting) onClose(); }}>
    <div className="repair-dialog" role="dialog" aria-modal="true" aria-labelledby="repair-dialog-title">
      <header className="repair-dialog-head">
        <span className="repair-dialog-icon" aria-hidden><Wrench size={18} /></span>
        <div className="repair-dialog-title">
          <h2 id="repair-dialog-title">无损修复确认</h2>
          <p>无损重建时间戳，不重新编码、不改音频载荷；低优先级后台执行。</p>
        </div>
        <Button className="repair-dialog-close" autoFocus aria-label="关闭确认框"
          onClick={() => { if (!submitting) onClose(); }} disabled={submitting}><X size={16} aria-hidden /></Button>
      </header>

      {loading && <State mode="loading" title="正在进行修复预检" detail="只做有界本地读取，不会修改或转换视频。" />}
      {!loading && loadError != null && <div className="repair-banner repair-banner-danger" role="alert">
        <strong>预检失败</strong><span>{errorMessage(loadError)}</span>
        <div className="repair-actions"><Button onClick={loadPreview}>重试预检</Button></div>
      </div>}

      {preview && <>
        <p className="repair-dialog-summary-line" aria-label="预检结果">{summaryBits.join(' · ')}</p>
        {spaceShort && <p className="repair-error-text repair-dialog-space" role="alert">
          <AlertTriangle size={13} aria-hidden /> 可用空间低于峰值估算，执行前会再次预检；空间不足时暂停批次。
        </p>}
        {rateGroups.length > 0 && <ul className="repair-rate-list" aria-label="帧率分组">
          {rateGroups.map(group => <li key={group.key} className="repair-rate-row"
            title={group.rates.length > 0 ? `精确帧率：${group.rates.join('、')}` : undefined}>
            <span className="repair-chip repair-chip-info">{group.label}</span>
            <span className="repair-note">{group.count} 个</span>
          </li>)}
        </ul>}
        <p className="repair-dialog-notice">{autoDelete ? repairDefaultNotice : repairRetainNotice}</p>
        {requirePlayback && <p className="repair-note">策略要求修复后由管理员在飞牛确认实际直放（非转码）并通过确认，才会按策略处理备份。</p>}
        {skipped.length > 0 && <ul className="repair-skip-list" aria-label="跳过项">
          {skipped.map(item => <li key={item.film_id} className="repair-skip-row">
            <strong className="repair-code">{filmLabels?.[item.film_id] || item.film_id}</strong>
            <span className="repair-note">{item.detail || item.code || '不满足无损修复条件'}</span>
            <span className="repair-chip repair-chip-warn">跳过</span>
          </li>)}
        </ul>}
        <details className="repair-dialog-more">
          <summary>备份与调度细节</summary>
          <p>调度：现在排队 · 低优先级（单并发；全天可运行，系统忙时自动让出）。</p>
          <p>备份：原片同卷受保护目录（<code>.javsp-repair/&lt;任务ID&gt;/</code>，权限 0700/0600；不对外提供下载）。</p>
        </details>

        {eligible.length > 0 ? <section className="repair-confirm-box" aria-label="确认项">
          <h3><ShieldCheck size={15} aria-hidden /> 执行前确认</h3>
          <label className="repair-check">
            <input type="checkbox" checked={confirmed} onChange={event => setConfirmed(event.target.checked)} />
            <span>{repairConsentText(autoDelete)}</span>
          </label>
          {submitError != null && <p className="repair-error-text" role="alert">提交失败：{errorMessage(submitError)}</p>}
          <div className="repair-actions repair-dialog-actions">
            <Button className="primary" onClick={submit} disabled={!canSubmit}>
              {submitting ? '正在提交…' : `确认修复 ${eligible.length} 个`}
            </Button>
            <Button onClick={() => { if (!submitting) onClose(); }} disabled={submitting}>取消</Button>
          </div>
        </section> : <section className="repair-confirm-box">
          <p className="repair-note">当前选择没有可无损修复的影片；请返回清单检查原因，或取消后重新选择高风险视频。</p>
          <div className="repair-actions repair-dialog-actions"><Button onClick={onClose}>关闭</Button></div>
        </section>}
      </>}
    </div>
  </div>;
}
