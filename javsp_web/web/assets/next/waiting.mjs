import { action, esc, heading, nav, state } from './ui.mjs';

const unavailable = '<span class="chip warning">未接通</span>';
const plannedPanel = (title, text) => `<section class="panel planned"><div class="section-heading"><h2>${title}</h2>${unavailable}</div><p>${text}</p></section>`;

export function waiting({ outlet }, name) {
  let content;
  if (name === 'discover') {
    content = heading('发现', '查看外部资料来源与本地馆藏的关联。') + plannedPanel('外部目录', '发现服务尚未接通，暂无可浏览的目录或关联结果。') + `<div class="actions">${nav('library', '浏览本地影片', 'button primary')}${nav('rankings', '查看排行榜状态')}</div>`;
  } else if (name === 'rankings') {
    content = heading('排行榜', '按来源和周期浏览排名。') + plannedPanel('榜单来源', '当前没有榜单接口，来源、周期、名次和更新时间均不可用。') + nav('library', '浏览本地影片');
  } else if (name === 'subscriptions') {
    content = heading('订阅', '跟踪单片和演员的入库进度。') + `<div class="two-panels">${plannedPanel('单片订阅', '未连接单片订阅服务，无法添加番号或刷新订阅。')}${plannedPanel('演员订阅', '未连接演员订阅服务，无法添加演员或刷新订阅。')}</div>` + `<div class="two-panels">${plannedPanel('待入库', '服务接通后显示等待整理的订阅影片。')}${plannedPanel('已入库', '服务接通后显示已匹配的本地影片。')}</div><div class="actions">${action('刷新订阅', 'refresh', '', true)}${nav('organize', '手动整理', 'button primary')}</div>`;
  } else {
    content = heading('图搜', '选择一张图片，查找对应的影片。') + `<section class="panel planned"><div class="section-heading"><h2>图片查询</h2>${unavailable}</div><p>还没有图片索引和检索服务。图片只在本地选择，不会上传。</p><label class="file-input">选择图片<input type="file" accept="image/*"></label><p id="selected-image" role="status">未选择图片</p>${action('开始图搜', 'search', 'primary', true)}</section>${state('查询结果不可用', '部署图片索引和计算服务后，匹配项可打开影片详情。', { kind: 'offline' })}`;
  }
  outlet.innerHTML = content;
  const input = outlet.querySelector('input[type=file]');
  if (input) input.addEventListener('change', () => {
    outlet.querySelector('#selected-image').innerHTML = input.files.length ? `已选择 ${esc(input.files[0].name)}，未上传。` : '未选择图片';
  });
}
