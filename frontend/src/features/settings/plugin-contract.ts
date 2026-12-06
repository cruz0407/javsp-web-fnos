export type InstallAction = 'install' | 'update';

export type PluginInfo = {
  id: string;
  name: string;
  version: string;
  description?: string | null;
};

/** Contract shared by the ZIP and market preflight endpoints. */
export type InstallPreflight = {
  token: string;
  action: InstallAction;
  plugin: PluginInfo;
  compatibility: { ok: boolean; reasons: string[] };
  installed: boolean;
};

export type MarketEntry = {
  plugin_id: string;
  name: string;
  version: string;
  description?: string | null;
  source?: string | null;
  installed_version?: string | null;
};

export type MarketIndex = {
  source: string;
  updated_at?: string | null;
  entries: MarketEntry[];
};

export type MarketEntryState = {
  label: string;
  action: InstallAction | null;
  installedVersion: string;
};

export const pluginPreflightPath = '/api/sakura/plugins/install/preflight';
export const pluginConfirmPath = '/api/sakura/plugins/install/confirm';
export const marketInstallPreflightPath = '/api/sakura/market/install/preflight';

export const marketPath = (search: string) => `/api/sakura/market?search=${encodeURIComponent(search)}`;

export function isZipFile(file: Pick<File, 'name' | 'type'>) {
  return /\.zip$/i.test(file.name)
    || file.type === 'application/zip'
    || file.type === 'application/x-zip-compressed';
}

export function pluginUploadForm(file: File) {
  const form = new FormData();
  form.append('file', file);
  return form;
}

export function marketPreflightPayload(entry: Pick<MarketEntry, 'plugin_id' | 'version'>) {
  return { plugin_id: entry.plugin_id, version: entry.version };
}

export function marketEntryState(entry: Pick<MarketEntry, 'version' | 'installed_version'>): MarketEntryState {
  const installedVersion = entry.installed_version?.trim() ?? '';
  if (!installedVersion) return { label: '未安装', action: 'install', installedVersion };
  if (installedVersion === entry.version) return { label: '已是最新', action: null, installedVersion };
  return { label: '可更新', action: 'update', installedVersion };
}
