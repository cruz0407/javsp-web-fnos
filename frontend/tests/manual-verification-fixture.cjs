// Controllable stand-in for the manual browser API, noVNC asset and desktop socket.
const http = require('node:http');
const crypto = require('node:crypto');

function send(response, status, payload, contentType = 'application/json') {
  const body = typeof payload === 'string' ? payload : JSON.stringify(payload);
  response.writeHead(status, { 'Content-Type': contentType, 'Cache-Control': 'no-store' });
  response.end(body);
}

function readBody(request) {
  return new Promise((resolve, reject) => {
    let raw = '';
    request.setEncoding('utf8');
    request.on('data', chunk => { raw += chunk; });
    request.on('end', () => { try { resolve(raw ? JSON.parse(raw) : {}); } catch (error) { reject(error); } });
    request.on('error', reject);
  });
}

function desktopPage(pathname, socketHost) {
  return `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>模拟远程桌面</title>
<style>html,body{height:100%;margin:0;background:#111;color:#f1aa9e;font:16px system-ui;display:grid;place-items:center}
small{color:#bab0af;display:block;margin-top:8px}</style></head><body><main>模拟远程浏览器桌面<small>${pathname}</small></main>
<script>const query = new URLSearchParams(location.search); const path = query.get('path') || '';
let desktop = null;
if (path) { const id = path.split('/')[3] || ''; desktop = new WebSocket('ws://${socketHost}/api/manual-browser/' + encodeURIComponent(id) + '/desktop'); }
addEventListener('pagehide', () => { try { desktop?.close(); } catch {} });
</script></body></html>`;
}

function start() {
  return new Promise(resolve => {
    const state = {
      sessions: [], fail: false, requests: [], deletes: [], refreshes: [], extends: [],
      vncHeads: 0, vncLoads: 0, upgrades: 0, activeSockets: 0, socketPaths: [],
    };
    const sockets = new Set();
    let socketHost = '';
    const server = http.createServer(async (request, response) => {
      const url = new URL(request.url, 'http://preview.test');
      try {
        if (url.pathname === '/__state') {
          if (request.method === 'POST') {
            const body = await readBody(request);
            if (Array.isArray(body.sessions)) state.sessions = body.sessions;
            if (typeof body.fail === 'boolean') state.fail = body.fail;
            return send(response, 200, { ok: true });
          }
          return send(response, 200, state);
        }
        if (url.pathname === '/__reset' && request.method === 'POST') {
          state.requests = []; state.deletes = []; state.refreshes = []; state.extends = [];
          state.vncHeads = 0; state.vncLoads = 0;
          state.upgrades = 0; state.socketPaths = [];
          return send(response, 200, { ok: true });
        }
        if (url.pathname === '/api/auth/me') return send(response, 200, { username: 'preview', role: 'admin' });
        if (url.pathname === '/api/manual-browser' && request.method === 'GET') {
          state.requests.push({ method: request.method, path: url.pathname });
          if (state.fail) return send(response, 503, { detail: '模拟状态接口故障' });
          return send(response, 200, { sessions: state.sessions });
        }
        if (url.pathname.startsWith('/api/manual-browser/') && request.method === 'DELETE') {
          const id = decodeURIComponent(url.pathname.split('/')[3] || '');
          state.requests.push({ method: request.method, path: url.pathname });
          state.deletes.push(id);
          state.sessions = state.sessions.filter(session => session.id !== id);
          return send(response, 200, { ok: true });
        }
        if (url.pathname.startsWith('/api/manual-browser/') && request.method === 'POST') {
          const parts = url.pathname.split('/');
          const id = decodeURIComponent(parts[3] || '');
          const action = parts[4] || '';
          state.requests.push({ method: request.method, path: url.pathname });
          const session = state.sessions.find(item => item.id === id);
          if (!session || !['refresh', 'extend'].includes(action)) {
            return send(response, 404, { detail: '验证会话已结束或不可操作' });
          }
          if (action === 'refresh') {
            await new Promise(resolve => setTimeout(resolve, 150));
            state.refreshes.push(id);
          } else {
            session.expires_at = Number(session.expires_at) + 120;
            state.extends.push(id);
          }
          return send(response, 200, { ok: true, session });
        }
        if (url.pathname === '/google-browser/vnc.html') {
          if (request.method === 'HEAD') { state.vncHeads += 1; response.writeHead(200, { 'Content-Type': 'text/html' }); return response.end(); }
          state.vncLoads += 1;
          return send(response, 200, desktopPage(url.search, socketHost), 'text/html; charset=utf-8');
        }
        send(response, 404, { detail: 'not found' });
      } catch (error) {
        send(response, 500, { detail: String(error) });
      }
    });
    server.on('connection', socket => {
      sockets.add(socket);
      socket.on('close', () => sockets.delete(socket));
    });
    server.on('upgrade', (request, socket) => {
      const url = new URL(request.url, 'http://preview.test');
      const key = request.headers['sec-websocket-key'] || '';
      const accept = crypto.createHash('sha1').update(key + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11').digest('base64');
      state.upgrades += 1;
      state.activeSockets += 1;
      state.socketPaths.push(url.pathname);
      socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`);
      socket.on('data', chunk => { if ((chunk[0] & 0x0f) === 0x8) socket.destroy(); });
      socket.on('close', () => { state.activeSockets = Math.max(0, state.activeSockets - 1); });
      socket.on('error', () => {});
    });
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      socketHost = `127.0.0.1:${port}`;
      resolve({
        url: `http://127.0.0.1:${port}`,
        state,
        close: () => new Promise(done => {
          for (const socket of sockets) socket.destroy();
          server.close(done);
        }),
      });
    });
  });
}

module.exports = { start };