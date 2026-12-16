const input = document.querySelector('input');
const status = document.querySelector('[role=status]');
const link = document.querySelector('a');
let current;

function show(nas) {
  current = nas;
  input.value = nas;
  link.href = nas + '/login';
  link.hidden = false;
}

chrome.storage.local.get('nas').then(({nas}) => { if (nas) show(nas); });
const permission = url => `${url.protocol}//${url.hostname}/*`;
document.querySelector('form').addEventListener('submit', async event => {
  event.preventDefault();
  try {
    const url = new URL(input.value.trim());
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password || url.search || url.hash || url.pathname !== '/') {
      status.textContent = '请填写 JavSP 根地址，仅含协议、主机和端口';
      return;
    }
    const origin = permission(url);
    if (!await chrome.permissions.request({origins: [origin]})) {
      status.textContent = '请选择允许访问 NAS，或重新填写地址';
      return;
    }
    await chrome.storage.local.set({nas: url.origin});
    if (current && permission(new URL(current)) !== origin) {
      await chrome.permissions.remove({origins: [permission(new URL(current))]});
    }
    show(url.origin);
    status.textContent = '设置已保存。请登录 JavSP 并刷新 JavSP 页面，再刷新 JavDB 页面。';
  } catch {
    status.textContent = '保存设置失败，请检查地址和浏览器授权';
  }
});
