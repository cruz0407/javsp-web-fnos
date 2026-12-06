export type CopyValues = { title?: string; plot?: string };
export type CopyPreview = {
  code: string;
  source: string;
  source_url: string;
  original: CopyValues;
  translated: CopyValues | null;
  translation_error: string;
  existing: { title: string; plot: string; manual: boolean };
};
export type CopySelection = { title: boolean; plot: boolean };

/** Show the translation only when the user asked for it and the server supplied it. */
export function previewCopy(preview: CopyPreview, translate: boolean): CopyValues {
  const translated = translate && preview.translated ? preview.translated : {};
  return {
    title: translated.title?.trim() || preview.original.title?.trim() || '',
    plot: translated.plot?.trim() || preview.original.plot?.trim() || '',
  };
}

export function copySelection(preview: CopyPreview, translate = false): CopySelection {
  const values = previewCopy(preview, translate);
  return { title: Boolean(values.title), plot: Boolean(values.plot) };
}

/** Send only the fields the user explicitly confirmed. Missing copy is not blanked. */
export function copySavePayload(preview: CopyPreview, translate: boolean, selection: CopySelection): CopyValues {
  const values = previewCopy(preview, translate);
  const payload: CopyValues = {};
  if (selection.title && values.title) payload.title = values.title;
  if (selection.plot && values.plot) payload.plot = values.plot;
  return payload;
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
