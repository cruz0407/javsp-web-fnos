import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { post } from '../../api';
import { invalidateFilmDetails, refreshOverviews, useApi } from '../../query';
import { Button } from '../../ui';
import { formAction, put, QueryContent, text, useCommand } from './controls';

type CollectionRules = {
  duration_threshold_minutes: number;
  number_features: string[];
  suffix_number_features: string[];
  tag_names: string[];
};
const path = '/api/library/collection/rules';
const separator = /[\n,，]+/;

function lines(values: string[] = []) {
  return values.join('\n');
}

function list(data: FormData, name: string, label: string) {
  const values = text(data, name).split(separator).map(value => value.trim()).filter(Boolean);
  if (values.length > 200) throw new Error(`${label}最多 200 项`);
  const tooLong = values.find(value => value.length > 200);
  if (tooLong) throw new Error(`${label}单项不能超过 200 个字符`);
  return values;
}

export function CollectionRules() {
  const query = useApi<CollectionRules>(path);
  const client = useQueryClient();
  const command = useCommand();
  const [reset, setReset] = useState(0);

  async function save(data: FormData, recompute: boolean) {
    const threshold = Number(text(data, 'duration_threshold_minutes'));
    if (!Number.isInteger(threshold) || threshold < 1 || threshold > 10080) {
      throw new Error('合集时长阈值必须是 1 到 10080 之间的整数分钟');
    }
    const payload = {
      duration_threshold_minutes: threshold,
      number_features: list(data, 'number_features', '番号前缀'),
      tag_names: list(data, 'tag_names', '标签'),
    };
    const result = await put<{ rules: CollectionRules }>(path, payload);
    client.setQueryData([path], result.rules);
    setReset(value => value + 1);
    if (!recompute) return '合集判定规则已保存。';
    const recomputed = await post<{ updated: number }>('/api/library/collection/recompute');
    // Recompute changes film details and overview cards; sub-resources
    // (playback, preview status, children) and task lists are untouched.
    await refreshOverviews();
    await invalidateFilmDetails();
    return `规则已保存并重算 ${recomputed.updated} 部影片；人工标记保持不变。`;
  }

  return <section className="panel"><h2>合集判定规则</h2>
    <p>自动判定沿用 SakuraMedia <code>sakuramedia_judge_collecttion_movie</code> 0.2.9：时长达到阈值、番号命中前缀集合，或标签命中标签集合时判为合集。前缀和标签忽略首尾空格与大小写，多个值之间为「或」。人工标记始终优先，重算不会覆盖。</p>
    <QueryContent query={query} title="合集判定规则">{rules => <form key={reset} className="migration-stack" onSubmit={event => formAction(event, data => void command.run(() => save(data, false)))}>
      <fieldset className="migration-stack" disabled={command.busy}>
        <div className="migration-grid">
          <label>合集时长阈值（分钟）<input name="duration_threshold_minutes" type="number" min={1} max={10080} step={1} required defaultValue={rules.duration_threshold_minutes} /></label>
        </div>
        <div className="migration-grid">
          <label>番号前缀集合<textarea name="number_features" rows={5} maxLength={40000} defaultValue={lines(rules.number_features)} aria-describedby="collection-prefix-help" />
            <small id="collection-prefix-help">每行一个前缀，也接受逗号分隔；留空表示不按番号前缀判定。</small></label>
          <label>标签集合<textarea name="tag_names" rows={5} maxLength={40000} defaultValue={lines(rules.tag_names)} aria-describedby="collection-tag-help" />
            <small id="collection-tag-help">每行一个完整标签，也接受逗号分隔；留空表示不按标签判定。</small></label>
        </div>
        {rules.suffix_number_features.length > 0 && <p className="migration-config">当前另有番号后缀规则：{rules.suffix_number_features.join('、')}（由 API 维护，本表单不会覆盖）。</p>}
        <div className="actions">
          <Button type="submit" className="primary">保存规则</Button>
          <Button onClick={event => {
            const form = event.currentTarget.form;
            if (!form?.reportValidity()) return;
            const data = new FormData(form);
            void command.run(() => save(data, true));
          }}>保存并重算</Button>
        </div>
      </fieldset>
      {command.feedback}
    </form>}</QueryContent>
  </section>;
}
