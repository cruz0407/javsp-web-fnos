// Runs only on the configured JavSP origin. The page keeps the one-time token;
// this isolated bridge forwards it to the extension background and answers with
// an ack that never contains the token.
(() => {
  if (window.__javspRankingBridge) return;
  window.__javspRankingBridge = true;
  const channel = 'javsp-ranking-extension';

  window.addEventListener('message', event => {
    if (event.source !== window || event.origin !== location.origin) return;
    const data = event.data;
    if (!data || data.channel !== channel || data.type !== 'register') return;
    chrome.runtime.sendMessage({type: 'javsp-ranking-register', request: data.request}).then(reply => {
      window.postMessage({channel, type: 'ack', id: data.id, ok: !reply?.error, error: reply?.error || ''}, location.origin);
    }, () => {
      window.postMessage({channel, type: 'ack', id: data.id, ok: false, error: '扩展未响应，请刷新本页后重试'}, location.origin);
    });
  });

  addEventListener('pagehide', event => {
    if (event.persisted) return;
    chrome.runtime.sendMessage({type: 'javsp-ranking-pagehide'}).catch(() => {});
  });
})();
