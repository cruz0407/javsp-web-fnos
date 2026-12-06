import { ApiError, post, sessionExpired } from '../../api';
import {
  marketInstallPreflightPath, marketPreflightPayload, pluginConfirmPath, pluginPreflightPath, pluginUploadForm,
} from './plugin-contract';
import type { InstallPreflight, MarketEntry } from './plugin-contract';

export async function uploadPreflight(file: File): Promise<InstallPreflight> {
  let response: Response;
  try {
    response = await fetch(pluginPreflightPath, {
      method: 'POST', credentials: 'same-origin', body: pluginUploadForm(file),
    });
  } catch {
    throw new ApiError(0, '无法连接服务，请检查网络后重试。');
  }
  const payload = await response.json().catch(() => null);
  if (response.ok && payload !== null) return payload as InstallPreflight;
  if (response.status === 401) sessionExpired.dispatchEvent(new Event('expired'));
  const detail: unknown = payload?.detail;
  const message = Array.isArray(detail) ? detail.map(item => item.msg).filter(Boolean).join('；')
    : typeof detail === 'string' ? detail : '';
  throw new ApiError(response.status, message || `服务返回 ${response.status}，请稍后重试。`);
}

export const marketPreflight = (entry: Pick<MarketEntry, 'plugin_id' | 'version'>) =>
  post<InstallPreflight>(marketInstallPreflightPath, marketPreflightPayload(entry));

export const confirmInstall = (token: string) =>
  post<{ ok?: boolean }>(pluginConfirmPath, { token });
