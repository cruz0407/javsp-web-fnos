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
