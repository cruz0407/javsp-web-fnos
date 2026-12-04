import { useApi } from '../../query';
import { QueryContent } from './controls';
import { AiAccessForm, SkillsPanel } from '../assistant/AiAccess';
import type { AiSettingsData } from '../assistant/AiAccess';

const path = '/api/ai/settings';

export function AiSettings() {
  const query = useApi<AiSettingsData>(path);
  return <><section className="panel"><h2>AI 接入</h2><p>配置支持工具调用的模型。启用后可使用 AI 助手，也可在刮削预设中选择 AI 翻译。</p>
    <QueryContent query={query} title="AI 配置">{data => <AiAccessForm settings={data} />}</QueryContent>
  </section><SkillsPanel /></>;
}
