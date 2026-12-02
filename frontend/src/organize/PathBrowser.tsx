import { useState } from 'react';
import { Folder, FileVideo } from 'lucide-react';
import { useMutation } from '@tanstack/react-query';
import { errorMessage, post } from '../api';
import { useApi } from '../query';
import type { Browse } from '../types';
import { Button, Failure, Modal, State } from '../ui';

export function PathBrowser({ docker, choose, close }: { docker: boolean; choose: (path: string) => void; close: () => void }) {
  const [path, setPath] = useState('/');
  const content = useApi<Browse>(docker ? `/api/path/browse?${new URLSearchParams({ path })}` : null);
  const system = useMutation({
    mutationFn: (kind: 'directory' | 'file') => post<{ path?: string }>('/api/path/select', { kind }),
    onSuccess: value => { if (value.path) choose(value.path); },
  });
  const data = content.data;
  return <Modal title={docker ? '浏览服务器路径' : '本机文件选择'} onClose={close}>
    {docker ? <>
      {content.isError ? <Failure title="路径读取失败" error={content.error} retry={content.refetch} /> : !data ? <State title="正在读取目录" mode="loading" /> : <>
        <code>{data.path}</code><ul className="browse-list">
          {data.parent !== null && <li><Button onClick={() => setPath(data.parent!)}>上一级</Button></li>}
          {data.entries.map(entry => <li key={entry.path}><Button onClick={() => entry.kind === 'file' ? choose(entry.path) : setPath(entry.path)}>
            {entry.kind === 'file' ? <FileVideo size={16} aria-hidden /> : <Folder size={16} aria-hidden />}{entry.name}{entry.scraped ? ' · 已有资料' : ''}
          </Button></li>)}
        </ul><Button className="primary" onClick={() => choose(data.path)}>选择此目录</Button>
      </>}
    </> : <><p>选择窗口会在运行 JavSP WEB 的电脑上打开。</p><div className="actions">
      <Button disabled={system.isPending} onClick={() => system.mutate('directory')}>目录</Button>
      <Button disabled={system.isPending} onClick={() => system.mutate('file')}>视频文件</Button>
    </div>{system.isError && <p className="error-text" role="alert">{errorMessage(system.error)}</p>}</>}
    <div className="actions"><Button onClick={close}>取消</Button></div>
  </Modal>;
}
