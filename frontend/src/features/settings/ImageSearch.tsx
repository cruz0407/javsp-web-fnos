import { useEffect, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { request } from '../../api';
import { useApi } from '../../query';
import {
  canConfirmImageSearchCleanup,
  imageSearchSettingsPath,
  type ImageSearchSettings as ImageSearchSettingsData,
} from '../../image-search';
import { Button, Modal } from '../../ui';
import { QueryContent, put, useCommand } from './controls';

type CleanupResponse = { ok: boolean; removed: string[]; enabled: boolean; index_present: boolean };

function ImageSearchSettingsForm({ data, reload }: { data: ImageSearchSettingsData; reload: () => Promise<void> }) {
  const client = useQueryClient();
  const [enabled, setEnabled] = useState(data.enabled);
  const [cleanupOpen, setCleanupOpen] = useState(false);
  const [confirmed, setConfirmed] = useState(false);
  const save = useCommand();
  const cleanup = useCommand();
  const busy = save.busy || cleanup.busy;
  useEffect(() => { setEnabled(data.enabled); }, [data.enabled]);

  async function submit() {
    await save.run(async () => {
      const next = await put<ImageSearchSettingsData>(imageSearchSettingsPath, { enabled });
      client.setQueryData([imageSearchSettingsPath], next);
      // Any cached status belongs to the previous state; drop it so the page
      // reads fresh status only after an explicit enable.
      client.removeQueries({ predicate: query => query.queryKey[0] === '/api/image-search/status' });
      setEnabled(next.enabled);
      await reload();
      return next.enabled
        ? '已启用以图搜片：服务会在后台按需建立索引，已有有效索引会直接复用。'
        : '已关闭以图搜片：后台扫描已停止，已有索引保留，可在下方手动清理。';
    });
  }

  async function runCleanup() {
    await cleanup.run(async () => {
      const result = await request<CleanupResponse>('/api/image-search/index', {
        method: 'DELETE',
        data: { confirm: true },
      });
      client.setQueryData([imageSearchSettingsPath], {
        enabled: false,
        index_present: result.index_present,
      });
      await reload();
      setCleanupOpen(false);
      setConfirmed(false);
      return `已清理图搜索引（移除 ${result.removed.length} 个文件）；影片、NFO、媒体库和其他缓存未受影响。`;
    });
  }

  return <>
    <form className="migration-stack" onSubmit={event => { event.preventDefault(); void submit(); }}>
      <fieldset className="migration-stack" disabled={busy}>
        <label className="check"><input type="checkbox" checked={enabled} onChange={event => setEnabled(event.target.checked)} />启用以图搜片</label>
        <p>默认关闭。启用后服务按需建立并维护图片索引，用于按封面或剧照查找影片；关闭后停止后台扫描并隐藏图搜入口，已有索引默认保留。</p>
        <div className="actions"><Button type="submit" className="primary" disabled={busy || enabled === data.enabled}>保存设置</Button></div>
      </fieldset>
      {save.feedback}
    </form>
    {data.enabled === false && <section className="migration-item" aria-labelledby="image-search-cleanup-title">
      <div>
        <h3 id="image-search-cleanup-title">手动清理图搜索引</h3>
        <p>仅在关闭状态下可用。只删除以图搜片专用索引数据（<code>image-search.sqlite3</code> 及 SQLite 临时文件），不会删除影片、NFO、媒体库、共享指纹或其他缓存。{data.index_present ? '' : '当前没有可清理的索引文件。'}</p>
      </div>
      <div className="actions">
        <Button disabled={busy || !data.index_present} onClick={() => { setConfirmed(false); setCleanupOpen(true); }}>清理图搜索引</Button>
      </div>
    </section>}
    {!cleanupOpen && cleanup.feedback}
    {cleanupOpen && <Modal title="清理图搜索引" onClose={() => { if (!cleanup.busy) setCleanupOpen(false); }}>
      <p>只能删除以图搜片专用索引数据（<code>image-search.sqlite3</code> 及其 SQLite 临时文件）。此操作不会删除影片、NFO、媒体库、共享指纹或其他缓存，也不会改变「启用以图搜片」保持关闭。</p>
      <p>清理后图搜需要重新启用并等待索引重建才能使用，删除的索引无法恢复。</p>
      <label className="check"><input type="checkbox" checked={confirmed} onChange={event => setConfirmed(event.target.checked)} />我已了解后果，确认清理图搜索引</label>
      {cleanup.feedback}
      <div className="actions">
        <Button disabled={cleanup.busy} onClick={() => setCleanupOpen(false)}>取消</Button>
        <Button className="primary" disabled={!canConfirmImageSearchCleanup(data.enabled, confirmed, cleanup.busy)} onClick={() => { void runCleanup(); }}>确认清理图搜索引</Button>
      </div>
    </Modal>}
  </>;
}

export function ImageSearchSettings() {
  const query = useApi<ImageSearchSettingsData>(imageSearchSettingsPath);
  return <section className="panel"><h2>以图搜片</h2>
    <p>用相同或近似的封面、剧照查找影片。此开关保存到数据目录的 <code>image-search-settings.json</code>，跨重启保持；未配置过的新装与升级默认关闭。</p>
    <QueryContent query={query} title="以图搜片设置">
      {data => <ImageSearchSettingsForm data={data} reload={async () => { await query.refetch(); }} />}
    </QueryContent>
  </section>;
}