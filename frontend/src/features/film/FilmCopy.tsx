import { useRef, useState } from 'react';
import { ApiError, errorMessage, post, request, taskUrl } from '../../api';
import type { Task } from '../../types';
import { Button, Modal } from '../../ui';
import { copyAttemptLabel, copyAttemptSummary, copySavePayload, copySavedMessage, copySelection, copySourceLabel, previewCopy, translationErrorNeedsAiSettings, type CopyPreview, type CopySavePayload, type CopySaveResult, type CopySelection, type CopyValues } from './film-copy';

function CopyFields({ values, selection, setSelection }: {
  values: CopyValues; selection: CopySelection; setSelection: (value: CopySelection) => void;
}) {
  return <fieldset className="film-copy-fields">
    <legend>预览：确认要保存的简介</legend>
    {values.plot && <label className="film-copy-field" data-field="plot">
      <input type="checkbox" checked={selection.plot} onChange={event => setSelection({ ...selection, plot: event.target.checked })} />
      <span><strong>简介</strong><span>{values.plot}</span></span>
    </label>}
  </fieldset>;
}

export function FilmCopy({ task, code, refresh, level = 2 }: {
  task: Task; code?: string; refresh: () => unknown; level?: 2 | 3;
}) {
  const [open, setOpen] = useState(false);
  const [translate, setTranslate] = useState(false);
  const [preview, setPreview] = useState<CopyPreview | null>(null);
  const [selection, setSelection] = useState<CopySelection>({ plot: false });
  const [busy, setBusy] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [saved, setSaved] = useState('');
  const [savedWarning, setSavedWarning] = useState(false);
  const controller = useRef<AbortController | null>(null);

  async function load(withTranslation: boolean) {
    controller.current?.abort();
    const next = new AbortController();
    controller.current = next;
    setBusy(true);
    setError('');
    try {
      const data = await post<CopyPreview>(`${taskUrl(task.id)}/copy/fetch`, { translate: withTranslation }, next.signal);
      if (next.signal.aborted) return;
      setPreview(data);
      setSelection(copySelection(data, withTranslation));
    } catch (reason) {
      if (next.signal.aborted) return;
      setPreview(null);
      setError(errorMessage(reason));
    } finally {
      if (!next.signal.aborted) setBusy(false);
    }
  }

  function openPreview() {
    setOpen(true);
    setTranslate(false);
    setPreview(null);
    setError('');
    setSaved('');
    setSavedWarning(false);
    void load(false);
  }

  function closePreview() {
    controller.current?.abort();
    setOpen(false);
  }

  async function save() {
    if (!preview) return;
    const payload: CopySavePayload = copySavePayload(preview, translate, selection);
    if (!payload.plot) {
      setError('请勾选要保存的简介。');
      return;
    }
    setSaving(true);
    setError('');
    try {
      const result = await request<CopySaveResult>(`${taskUrl(task.id)}/copy`, { method: 'PUT', data: payload });
      await refresh();
      const message = copySavedMessage(result);
      setSaved(message.text);
      setSavedWarning(message.warning);
      closePreview();
    } catch (reason) {
      setError(reason instanceof ApiError && reason.status === 0 ? '无法连接服务，请检查网络后重试。' : errorMessage(reason));
    } finally {
      setSaving(false);
    }
  }

  const values = preview ? previewCopy(preview, translate) : { plot: '' };
  const translationFailed = Boolean(translate && preview?.translation_error);
  const Heading = level === 3 ? 'h3' : 'h2';
  return <section className="film-detail-section film-copy" aria-labelledby="film-copy-title">
    <div className="film-copy-head">
      <div>
        <Heading id="film-copy-title">影片文案</Heading>
        <p>按预设的文案爬虫顺序抓取日文简介；首个同片且简介非空的来源生效。可翻译为中文，预览确认后只更新简介，标题保持正常刮削结果。</p>
      </div>
      <Button onClick={openPreview} disabled={!code} title={code ? '按番号抓取影片文案' : '影片缺少番号'}>
        {code ? '抓取影片文案' : '缺少番号'}
      </Button>
    </div>
    {saved && <p className={`film-copy-saved${savedWarning ? ' warning' : ''}`} role="status">{saved}</p>}
    {open && <Modal title="抓取影片文案" onClose={() => { if (!saving) closePreview(); }} className="film-copy-dialog">
      {busy && !preview && <p className="film-copy-status" role="status">正在读取影片文案…</p>}
      {error && <div className="film-copy-error">
        <p role="alert">{error}</p>
        {!preview && <Button onClick={() => void load(translate)}>重试抓取</Button>}
      </div>}
      {preview && <>
        <p className="film-copy-source">
          {preview.code} · {preview.source_label || copySourceLabel(preview.source)}
          {preview.source_version?.short_sha256 ? ` · ${preview.source_version.choice === 'custom' ? '自定义' : '内置'}版本 ${preview.source_version.short_sha256}` : ''}
          {preview.existing.manual && ' · 已有手工简介，只有你确认后才会覆盖'}
        </p>
        {copyAttemptSummary(preview) && <p className="film-copy-attempt-summary" role="status">{copyAttemptSummary(preview)}</p>}
        {!!preview.attempts?.length && <details className="film-copy-original">
          <summary>查看来源尝试记录（{preview.attempts.length}）</summary>
          <ul>{preview.attempts.map((attempt, index) => <li key={`${attempt.source}-${index}`}>
            <strong>#{index + 1} {attempt.label || copySourceLabel(attempt.source || '')}
              {attempt.version?.short_sha256 ? <small> · {attempt.version.choice === 'custom' ? '自定义' : '内置'} {attempt.version.short_sha256}</small> : null}
            </strong>
            {attempt.status === 'success' ? '：已采用' : `：${copyAttemptLabel(attempt)}（${attempt.reason || '未命中'}）${attempt.suggestion ? ` · 建议：${attempt.suggestion}` : ''}`}
          </li>)}</ul>
        </details>}
        <label className="checkbox film-copy-translate">
          <input type="checkbox" checked={translate} disabled={busy}
            onChange={event => { const next = event.target.checked; setTranslate(next); if (next) void load(true); }} />
          同时翻译为中文
        </label>
        {translationFailed && <div className="film-copy-error">
          <p role="alert">翻译失败：{preview.translation_error}。当前显示日文原文，可直接保存原文。</p>
          {translationErrorNeedsAiSettings(preview.translation_error)
            && <small>可在「AI 助手 → AI 接入」检查模型配置后重试。</small>}
          <div className="actions">
            <Button disabled={busy} onClick={() => void load(true)}>重试翻译</Button>
            <Button disabled={busy || saving} onClick={() => void save()}>保存日文原文</Button>
          </div>
        </div>}
        {busy && <p className="film-copy-status" role="status">正在翻译文案…</p>}
        <CopyFields values={values} selection={selection} setSelection={setSelection} />
        <details className="film-copy-original">
          <summary>查看日文简介原文</summary>
          <dl><div><dt>简介</dt><dd>{preview.original.plot || '未提供'}</dd></div></dl>
        </details>
        <div className="actions">
          <Button disabled={saving} onClick={closePreview}>取消</Button>
          <Button className="primary" disabled={saving || busy} onClick={() => void save()}>
            {saving ? '正在保存…' : '保存到影片资料'}
          </Button>
        </div>
      </>}
      {!busy && !preview && !error && <p className="film-copy-status" role="status">没有可预览的文案。</p>}
    </Modal>}
  </section>;
}
