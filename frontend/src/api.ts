type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';

type RequestOptions = { signal?: AbortSignal; method?: Method; data?: unknown; session?: boolean };
export class ApiError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

export const sessionExpired = new EventTarget();

export async function request<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const { signal, method = 'GET', data, session = true } = options;
  let response: Response;
  try {
    response = await fetch(path, {
      method, signal, credentials: 'same-origin',
      ...(data instanceof Blob ? { body: data } : data === undefined ? {}
        : { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) }),
    });
  } catch (error) {
    if (signal?.aborted) throw error;
    throw new ApiError(0, '无法连接服务，请检查网络后重试。');
  }
  const payload = await response.json().catch(() => null);
  if (response.ok && payload !== null) return payload as T;
  if (response.status === 401 && session) sessionExpired.dispatchEvent(new Event('expired'));
  const detail: unknown = payload?.detail;
  const message = Array.isArray(detail) ? detail.map(item => item.msg).filter(Boolean).join('；') : typeof detail === 'string' ? detail : '';
  throw new ApiError(response.status, message || `服务返回 ${response.status}，请稍后重试。`);
}

export const post = <T,>(path: string, data?: unknown, signal?: AbortSignal) => request<T>(path, { method: 'POST', data, signal });
export const put = <T,>(path: string, data?: unknown, signal?: AbortSignal) => request<T>(path, { method: 'PUT', data, signal });
export const errorMessage = (error: unknown) => error instanceof ApiError && error.status === 403
  ? `权限不足 · ${error.message}` : error instanceof Error ? error.message : '操作失败，请重试。';
export const taskUrl = (id: string) => `/api/tasks/${encodeURIComponent(id)}`;

export function httpLink(value?: string) {
  if (!value) return undefined;
  try {
    const url = new URL(value);
    return ['http:', 'https:'].includes(url.protocol) && !url.username && !url.password ? url.href : undefined;
  } catch { return undefined; }
}
