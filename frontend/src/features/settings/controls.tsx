import { useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { ApiError, errorMessage, sessionExpired } from '../../api';
import { Button, Failure, Modal, State } from '../../ui';

// The shared client handles other methods. Keep PUT on the same cookie and expiration contract.
export async function put<T>(path: string, data: unknown): Promise<T> {
  let response: Response;
  try {
    response = await fetch(path, {
      method: 'PUT', credentials: 'same-origin', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(data),
    });
  } catch {
    throw new ApiError(0, '无法连接服务，请检查网络后重试。');
  }
  const result = await response.json().catch(() => null);
  if (response.ok && result !== null) return result as T;
  if (response.status === 401) sessionExpired.dispatchEvent(new Event('expired'));
  const detail = result?.detail;
  const message = typeof detail === 'string' ? detail : Array.isArray(detail) ? detail.map(item => item.msg).filter(Boolean).join('；') : '';
  throw new ApiError(response.status, message || `服务返回 ${response.status}，请稍后重试。`);
}

export function useCommand() {
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<{ text: string; failed?: boolean }>();
  const pending = useRef(false);
  async function run(action: () => Promise<string | void>) {
    if (pending.current) return;
    pending.current = true;
    setBusy(true);
    setNotice(undefined);
    try {
      const text = await action();
      if (text) setNotice({ text });
    } catch (error) {
      setNotice({ text: errorMessage(error), failed: true });
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }
  return { busy, run, feedback: notice && <p role={notice.failed ? 'alert' : 'status'} className={notice.failed ? 'error-text' : undefined}>{notice.text}</p> };
}

export function Confirm({ title, detail, label, onClose, action }: {
  title: string; detail: string; label: string; onClose: () => void; action: () => Promise<void>;
}) {
  const command = useCommand();
  return <Modal title={title} onClose={() => { if (!command.busy) onClose(); }}><p>{detail}</p>{command.feedback}
    <div className="actions"><Button autoFocus disabled={command.busy} onClick={onClose}>取消</Button>
      <Button className="primary" disabled={command.busy} onClick={() => void command.run(async () => { await action(); onClose(); })}>{label}</Button>
    </div>
  </Modal>;
}

export function QueryContent<T>({ query, title, children }: {
  query: { data: T | undefined; isError: boolean; error: unknown; refetch: () => unknown };
  title: string; children: (data: T) => ReactNode;
}) {
  if (query.isError) return <Failure title={`无法读取${title}`} error={query.error} retry={query.refetch} />;
  if (query.data === undefined) return <State mode="loading" title={`正在读取${title}`} />;
  return children(query.data);
}

export function formAction(event: FormEvent<HTMLFormElement>, action: (data: FormData) => void) {
  event.preventDefault();
  action(new FormData(event.currentTarget));
}

export const text = (data: FormData, name: string) => String(data.get(name) ?? '');
export const segment = encodeURIComponent;
export const dateTime = (value?: string | number) => value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '—';
