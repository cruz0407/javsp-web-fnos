export type CopyValues = { plot?: string };
export type CopySavePayload = { plot: string; original_plot?: string };
export type CopyAttempt = { source?: string; label?: string; status?: string; reason?: string };
export type CopyPreview = {
  code: string;
  source: string;
  source_label?: string;
  source_url: string;
  original: CopyValues;
  translated: CopyValues | null;
  translation_error: string;
  existing: { plot: string; manual: boolean };
  attempts?: CopyAttempt[];
};
export type CopySelection = { plot: boolean };

const COPY_SOURCE_LABELS: Record<string, string> = {
  dmm: 'DMM/FANZA', jav321: 'Jav321 备用来源', airavfix: 'AirAV（修复版）',
  jav321fix: 'Jav321（修复版）', fanza: 'FANZA', arzon: 'Arzon', arzon_iv: 'Arzon IV',
  dl_getchu: 'DL Getchu', gyutto: 'Gyutto', mgstage: 'MGStage', njav: 'NJav', prestige: 'Prestige',
};

/** Name the source that actually answered, never the primary source blindly. */
export function copySourceLabel(source: string): string {
  return COPY_SOURCE_LABELS[source] ?? (source || '未知来源');
}

/** Show the translation only when the user asked for it and the server supplied it. */
export function previewCopy(preview: CopyPreview, translate: boolean): CopyValues {
  const translated = translate && preview.translated ? preview.translated : {};
  return { plot: translated.plot?.trim() || preview.original.plot?.trim() || '' };
}

export function copySelection(preview: CopyPreview, translate = false): CopySelection {
  return { plot: Boolean(previewCopy(preview, translate).plot) };
}

/** Send the confirmed plot plus its Japanese source for originalplot. */
export function copySavePayload(preview: CopyPreview, translate: boolean, selection: CopySelection): CopySavePayload {
  const plot = previewCopy(preview, translate).plot;
  if (!selection.plot || !plot) return { plot: '' };
  const original = preview.original.plot?.trim();
  return original ? { plot, original_plot: original } : { plot };
}

export type CopySaveResult = {
  ok: boolean;
  target?: 'task' | 'library' | 'media';
  film_id?: string;
  dvdid?: string;
  nfo_path?: string;
  nfo_error?: string;
};

/** Make the persistence target and NFO result visible after a save. */
export function copySavedMessage(result: CopySaveResult): { text: string; warning: boolean } {
  const target = result.target === 'library' ? '影片库记录'
    : result.target === 'media' ? '媒体服务器资料' : '任务资料';
  const base = `已保存影片文案到${target}${result.film_id ? `（${result.film_id}）` : ''}。`;
  if (result.nfo_error) return { text: `${base}NFO 未更新：${result.nfo_error}`, warning: true };
  if (result.nfo_path) return { text: `${base}NFO：${result.nfo_path}`, warning: false };
  if (result.target === 'media') return { text: `${base}该记录没有本地 NFO。`, warning: false };
  return { text: base, warning: false };
}

export function translationErrorNeedsAiSettings(error: string): boolean {
  return /AI|模型|接口|密钥|连接|Skill/i.test(error);
}
