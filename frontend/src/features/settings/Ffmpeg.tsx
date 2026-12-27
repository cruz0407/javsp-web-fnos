import { useState } from 'react';
import { post } from '../../api';
import { useApi } from '../../query';
import { Button } from '../../ui';
import { QueryContent, formAction, put, useCommand } from './controls';

const path = '/api/ffmpeg/settings';

type Backend = { name: string; listed: boolean; device: string; ready: boolean; reason: string };
type Effective = { requested: string; name: string; device: string; reason: string; hardware: boolean };
type Status = {
  policy_warning?: boolean; mode: string; source: 'setting' | 'env' | 'default'; env_mode: string; modes: string[];
  effective: Effective; backends: Backend[]; platform: string; ffmpeg: string; ffmpeg_version: string; docker: boolean;
};
type VerifyResult = {
  ok: boolean; mode: string; backend: string; device: string; elapsed_ms: number;
  error: string; message: string; switched_to: string;
};

const labels: Record<string, string> = {
  none: '关闭（纯软件解码）', auto: '自动（推荐，探测到可用设备才启用）',
  vaapi: '指定 VAAPI（Linux Intel / AMD）', qsv: '指定 QSV（Intel）',
  cuda: '指定 CUDA（NVIDIA）', d3d11va: '指定 D3D11VA（Windows）',
};
const backendLabels: Record<string, string> = {
  vaapi: 'VAAPI', qsv: 'QSV', cuda: 'CUDA', d3d11va: 'D3D11VA',
};
const modeLabel = (mode: string) => labels[mode] ?? mode;

function Backends({ data }: { data: Status }) {
  return <div className="migration-stack" aria-label="检测到的硬件解码后端">
    {data.backends.map(backend => <article className="migration-item" key={backend.name}>
      <div>
        <strong>{backendLabels[backend.name] ?? backend.name}</strong>
        <p>{backend.listed
          ? backend.device ? `设备：${backend.device}` : '无需设备节点'
          : 'FFmpeg 未列出该后端'}
          {backend.ready ? '' : backend.reason ? ` · ${backend.reason}` : ' · 不可用'}</p>
      </div>
      <span className={`ffmpeg-badge${backend.ready ? ' is-ready' : ''}`}>{backend.ready ? '可用' : '不可用'}</span>
    </article>)}
  </div>;
}

function Hints({ data }: { data: Status }) {
  const vaapi = data.backends.find(backend => backend.name === 'vaapi');
  const cuda = data.backends.find(backend => backend.name === 'cuda');
  const hints: string[] = [];
  if (data.policy_warning) hints.push('策略文件损坏、版本未知或无法读取；原件已保留，请管理员检查。');
  if (!data.ffmpeg) hints.push('未找到 ffmpeg，预览与抽帧都无法运行，请检查安装或镜像。');
  if (data.platform.startsWith('linux') && !vaapi?.ready) {
    hints.push('Linux / NAS：Docker 需透传核显设备（docker run --device /dev/dri，Compose 用 devices: ["/dev/dri:/dev/dri"]），宿主机需加载核显驱动；仅挂载目录不够。');
  }
  if (data.platform.startsWith('linux') && !cuda?.ready) {
    hints.push('NVIDIA：需要安装 NVIDIA Container Toolkit 并使用 --gpus all（或 gpus: all），只透传 /dev/nvidia* 不一定可用。');
  }
  if (data.docker && !data.effective.hardware) hints.push('当前在容器内运行：未探测到可用设备时保持软件解码，不会假装启用硬件加速。');
  if (data.source === 'env') hints.push(`当前策略来自环境变量 JAVSP_FFMPEG_HWACCEL=${data.env_mode}；保存后以页面选择为准。`);
  if (!hints.length) return null;
  return <div className="ffmpeg-hints">{hints.map(hint => <p key={hint}>{hint}</p>)}</div>;
}

function FfmpegForm({ data, reload }: { data: Status; reload: () => Promise<void> }) {
  const [mode, setMode] = useState(data.mode);
  const [result, setResult] = useState<VerifyResult>();
  const save = useCommand();
  const verify = useCommand();
  const busy = save.busy || verify.busy;
  const effective = data.effective;
  return <>
    <div className="migration-grid ffmpeg-facts">
      <div className="ffmpeg-fact"><span>保存的策略</span><strong>{data.source === 'setting' ? modeLabel(data.mode) : '无有效保存值'}</strong>
        <small>当前策略：{data.mode} · 来源：{{setting: '设置文件', env: '环境变量', default: '默认值'}[data.source]}</small></div>
      <div className="ffmpeg-fact"><span>实际生效</span><strong>{effective.hardware ? effective.name : '软件解码'}</strong>
        <small>{effective.device && `设备 ${effective.device} `}{effective.reason}</small></div>
      <div className="ffmpeg-fact"><span>FFmpeg</span><strong>{data.ffmpeg_version || (data.ffmpeg ? '已安装' : '未安装')}</strong>
        <small>{data.ffmpeg || '—'}</small></div>
    </div>
    <form className="migration-stack" onSubmit={event => formAction(event, () => void save.run(async () => {
      const next = await put<Status>(path, { mode });
      setMode(next.mode);
      setResult(undefined);
      await reload();
      return `已保存：${modeLabel(next.mode)}，下一次预览/抽帧生效`;
    }))}>
      <fieldset className="migration-stack" disabled={busy}>
        <label>硬件解码策略
          <select name="mode" value={mode} onChange={event => { setMode(event.target.value); setResult(undefined); }}>
            {data.modes.map(value => <option key={value} value={value}>{modeLabel(value)}</option>)}
          </select>
        </label>
        <p>只加速解码；画面仍由原有滤镜缩放并编码为同样的 JPEG。硬件失败会自动重试一次软件解码。</p>
        <div className="actions">
          <Button type="submit" className="primary" disabled={busy || (mode === data.mode && data.source === 'setting')}>保存设置</Button>
          <Button type="button" disabled={busy} onClick={() => void verify.run(async () => {
            const outcome = await post<VerifyResult>('/api/ffmpeg/verify', { mode, reprobe: true });
            await reload();
            if (outcome.switched_to === 'none') {
              setMode('none');
            }
            setResult(outcome);
          })}>重新探测并验证硬解</Button>
        </div>
      </fieldset>
    </form>
    {result && <div className={`ffmpeg-result${result.ok ? ' is-ok' : ' is-failed'}`} role={result.ok ? 'status' : 'alert'}>
      <p><strong>首帧验证：{result.ok ? '硬件解码可用' : '未通过，抽帧可回退软件解码'}</strong></p>
      <p>策略：{modeLabel(result.mode)} · 实际后端：{result.backend === 'none' ? '软件解码' : result.backend}
        {result.device ? ` · 设备：${result.device}` : ''} · 耗时：{Math.round(result.elapsed_ms)} ms</p>
      <p>{result.message || result.error}</p>
      {result.switched_to === 'none' && <p>已将保存的策略切换为关闭（软件解码），已有预览不会重新生成，下一次抽帧使用软件解码。</p>}
    </div>}
    {save.feedback}{verify.feedback}
    <Backends data={data} />
    <Hints data={data} />
  </>;
}

export function FfmpegProcessing() {
  const status = useApi<Status>(path);
  return <section className="panel"><h2>FFmpeg 视频处理</h2>
    <p>影片预览图和 FC2 本地剧照由 FFmpeg 抽帧。保存策略后下一次预览/抽帧生效，无需重启服务。</p>
    <QueryContent query={status} title="FFmpeg 配置">{data =>
      <FfmpegForm data={data} reload={async () => { await status.refetch(); }} />}
    </QueryContent>
  </section>;
}
