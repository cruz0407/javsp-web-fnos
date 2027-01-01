import { useEffect, useState } from 'react';
import { errorMessage, request } from '../../api';
import { Button } from '../../ui';
import {
  capabilityStateLabel, capabilityTone, hardwareDecodeLabel, hardwareEncodeLabel,
  newRequestId, repairSettingsPath, resourceLines, yieldDetail, yieldLabel, type RepairPolicy as RepairPolicyValue,
  type RepairsSession,
} from '../../video-repair';
import './repair.css';

type SettingsResponse = { policy: RepairPolicyValue };

export function RepairPolicyPanel({ session, onSaved }: { session: RepairsSession; onSaved: () => void }) {
  const policy = session.policy;
  const [form, setForm] = useState<RepairPolicyValue>(policy);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [notice, setNotice] = useState('');
  useEffect(() => { setForm(policy); }, [policy.version]);

  const update = <K extends keyof RepairPolicyValue>(key: K, value: RepairPolicyValue[K]) =>
    setForm(previous => ({ ...previous, [key]: value }));

  function save() {
    if (saving) return;
    setSaving(true);
    setError(null);
    setNotice('');
    request<SettingsResponse>(repairSettingsPath, {
      method: 'POST',
      data: {
        request_id: newRequestId(), version: policy.version, enabled: form.enabled,
        max_active: form.max_active, priority: form.priority, decode_threads: form.decode_threads,
        io_mib_s: form.io_mib_s, cpu_percent: form.cpu_percent, rss_mib: form.rss_mib,
        reserve_gib: form.reserve_gib, adaptive_yield: form.adaptive_yield,
        hardware_decode: form.hardware_decode, window_enabled: form.window_enabled,
        window_start: form.window_start, window_end: form.window_end,
        auto_delete_verified_backup: form.auto_delete_verified_backup,
        require_playback: form.require_playback,
      },
    }).then(() => { setNotice('策略已保存；删除授权收紧即时生效，其他项下一片生效。'); onSaved(); })
      .catch(failure => setError(failure))
      .finally(() => setSaving(false));
  }

  const resources = session.resources;
  const decodeShort = session.hardware?.decode?.available ? '硬解 VAAPI 可用'
    : session.hardware?.decode?.state === 'off' ? '硬解：CPU 解码'
      : '硬解：回退 CPU';
  const yieldShort = resources?.adaptive_yield
    ? (resources.adaptive_yield.state === 'applied' ? 'PSI 自适应让步已生效' : `PSI：${capabilityStateLabel(resources.adaptive_yield.state)}`)
    : 'PSI 未启用';
  return <details className="repair-card repair-policy">
    <summary>
      <span className="repair-policy-summary-title"><strong>修复策略与资源能力</strong>
        <span className="repair-note">展开查看低优先级、硬解、PSI 与备份策略</span></span>
      <span className="repair-chips">
        <span className="repair-chip repair-chip-info">{resources?.summary || '资源能力未确认'}</span>
        <span className="repair-chip">{decodeShort}</span>
        <span className="repair-chip">{yieldShort}</span>
      </span>
    </summary>
    <div className="repair-policy-form">
      <div className="repair-policy-grid">
        <label>修复功能/队列总开关
          <select value={form.enabled ? '1' : '0'} onChange={event => update('enabled', event.target.value === '1')} disabled={!session.available}>
            <option value="0">关闭（默认，未启用）</option><option value="1">开启（管理员启用，仍需预检确认）</option>
          </select>
        </label>
        <label>调度优先级
          <select value={form.priority} onChange={event => update('priority', event.target.value)}>
            <option value="low">low · nice 19 + ionice idle（默认）</option>
            <option value="normal">normal · 不主动降权</option>
          </select>
        </label>
        <label>并发槽
          <select value={form.max_active} onChange={event => update('max_active', Number(event.target.value))}>
            <option value={1}>1 · 串行（默认）</option><option value={0}>0 · 暂停领取</option>
          </select>
        </label>
        <label>解码线程（探测及手动清理复核）
          <select value={form.decode_threads} onChange={event => update('decode_threads', Number(event.target.value))}>
            <option value={0}>自动 · 全部逻辑核（默认）</option><option value={1}>1</option><option value={2}>2</option>
          </select>
        </label>
        <label>CPU 软上限（可选，默认关闭）
          <select value={form.cpu_percent} onChange={event => update('cpu_percent', Number(event.target.value))}>
            <option value={0}>关闭 · 依赖 nice 让出（默认）</option>
            {[25, 50, 60, 80, 100].map(value => <option key={value} value={value}>{value}%（100=一核）</option>)}
          </select>
        </label>
        <label>I/O 软上限（可选，默认关闭）
          <select value={form.io_mib_s} onChange={event => update('io_mib_s', Number(event.target.value))}>
            <option value={0}>关闭 · 依赖 ionice idle（默认）</option>
            {[8, 16, 24, 40, 64].map(value => <option key={value} value={value}>{value} MiB/s 逻辑读写</option>)}
          </select>
        </label>
        <label>RSS 监控线（MiB，非硬限）
          <input type="number" min={384} max={1024} value={form.rss_mib} onChange={event => update('rss_mib', Number(event.target.value))} />
        </label>
        <label>磁盘保留线（GiB）
          <input type="number" min={5} max={100} value={form.reserve_gib} onChange={event => update('reserve_gib', Number(event.target.value))} />
        </label>
        <label>硬解后端
          <select value={form.hardware_decode} onChange={event => update('hardware_decode', event.target.value)}>
            <option value="auto">auto · 可用时 VAAPI，失败自动回退 CPU（默认）</option>
            <option value="cpu">cpu · 始终软件解码</option>
          </select>
        </label>
        <label>低峰窗口（可选，默认全天）
          <select value={form.window_enabled ? '1' : '0'} onChange={event => update('window_enabled', event.target.value === '1')}>
            <option value="0">关闭 · 全天低优先级运行（默认）</option><option value="1">开启时间窗口</option>
          </select>
        </label>
        <label>窗口开始（服务端时区）
          <input type="text" value={form.window_start} placeholder="01:00" onChange={event => update('window_start', event.target.value)} disabled={!form.window_enabled} />
        </label>
        <label>窗口结束（服务端时区）
          <input type="text" value={form.window_end} placeholder="06:00" onChange={event => update('window_end', event.target.value)} disabled={!form.window_enabled} />
        </label>
      </div>
      <label className="repair-policy-check"><input type="checkbox" checked={form.adaptive_yield} onChange={event => update('adaptive_yield', event.target.checked)} />自适应让步（仅当其他应用确实存在 CPU/磁盘 I/O 压力时短暂让出，自身读写与空闲不误报；至少保留 250ms/秒运行机会）</label>
      <label className="repair-policy-check"><input type="checkbox" checked={form.auto_delete_verified_backup} onChange={event => update('auto_delete_verified_backup', event.target.checked)} />仅允许全片复验通过后自动删除备份（快速校验不触发，需手动清理）</label>
      <label className="repair-policy-check"><input type="checkbox" checked={form.require_playback} onChange={event => update('require_playback', event.target.checked)} />要求管理员在飞牛确认实际直放（非转码）后才清理备份</label>
      <p className="repair-note">{session.available ? '修复功能由本页管理员开关控制（无需改动 compose/env）；部署端 JAVSP_REPAIR_ENABLED=0 只是可选强制禁用。' : `当前不可用：${session.reason || session.reason_code || '运行环境未就绪'}`}</p>
      <p className="repair-note">无损重建本身不转码、不依赖硬解。修复只快速校验结构和时间戳，不逐帧解码。手动清理修复后的备份时才执行全片复核，硬解失败回退 CPU。硬件编码能力：{hardwareEncodeLabel(session.hardware)}（有损硬件重编码需单独确认与独立验收，本版本不开放，保持无损默认）。</p>
      <div className="repair-resource-list">
        <p className="repair-note">{hardwareDecodeLabel(session.hardware)}</p>
        <p className="repair-note">优先级以最近一次工具启动时的读回为准。内存仅采样，不会自动终止任务，也不能防止 OOM。</p>
        {resourceLines(resources).map(({ label, item }) => {
          const sampled = item === resources?.rss_watch && item.state === 'applied';
          const tone = item.over_limit ? 'warn' : capabilityTone(item.state);
          const stateLabel = item.observed === '待运行' ? '待运行' : capabilityStateLabel(item.state);
          const status = sampled ? '已采样' : stateLabel;
          return <div key={label} className="repair-resource-row">
            <strong>{label}</strong>
            <span className={`repair-chip repair-chip-${tone}`}>{status}</span>
            <span>请求：{item.requested}；观测：{item.observed}{item.reason ? `；${item.reason}` : ''}</span>
          </div>;
        })}
      </div>
      {resources?.yield && <p className={resources.yielding ? 'repair-banner' : 'repair-note'}>{yieldLabel(resources)}。普通让步不是暂停，不会清理中间件。</p>}
      {yieldDetail(resources) && <p className="repair-note">{yieldDetail(resources)}</p>}
      {error != null && <p className="repair-error-text" role="alert">保存失败：{errorMessage(error)}</p>}
      {notice && <p className="repair-note" role="status">{notice}</p>}
      <div className="repair-actions">
        <Button className="primary" onClick={save} disabled={saving || !session.available}>{saving ? '正在保存…' : '保存策略'}</Button>
      </div>
    </div>
  </details>;
}
