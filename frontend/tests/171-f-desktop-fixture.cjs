// Controllable stand-in for v2 manual sessions, noVNC and the desktop socket.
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

function desktopPage(socketHost, fail, drop) {
  return `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>模拟远程桌面</title>
<style>html,body{height:100%;margin:0;background:#111;color:#f1aa9e;font:16px system-ui}
#noVNC_screen canvas{width:100%;height:100%;display:block}small{color:#bab0af;display:block;margin-top:8px}</style></head>
<body><div id="noVNC_status">Connecting</div><div id="noVNC_screen"></div>
<script>
const query = new URLSearchParams(location.search); const path = query.get('path') || '';
const status = document.getElementById('noVNC_status');
const screen = document.getElementById('noVNC_screen');
const canvas = document.createElement('canvas'); canvas.width = 640; canvas.height = 480;
screen.appendChild(canvas);
const ctx = canvas.getContext('2d');
${fail ? `status.textContent = 'Failed: desktop unavailable';` : `
let desktop = null; let drawn = false;
if (path) { const id = path.split('/')[3] || ''; desktop = new WebSocket('ws://${socketHost}/api/manual-browser/' + encodeURIComponent(id) + '/desktop'); }
if (desktop) desktop.onopen = () => { status.textContent = 'Connected';${drop ? ` setTimeout(() => { try { desktop.close(); } catch {} }, 120);` : ''} };
if (desktop) desktop.onclose = () => { status.textContent = 'Disconnected: connection closed'; };
if (desktop) desktop.onerror = () => { status.textContent = 'Failed: socket error'; };
const timer = setInterval(async () => {
  if (drawn) return;
  try {
    const frame = await fetch('/__frame', { cache: 'no-store' }).then(response => response.json());
    if (!frame.draw) return;
    ctx.fillStyle = '#7fb7c9'; ctx.fillRect(0, 0, canvas.width, canvas.height);
    ctx.fillStyle = '#ffffff'; ctx.fillRect(40, 40, 160, 90);
    drawn = true;
  } catch {}
}, 80);
addEventListener('pagehide', () => { clearInterval(timer); try { desktop?.close(); } catch {} });
`}
</script></body></html>`;
}

function start() {
  return new Promise(resolve => {
    const state = {
      sessions: [], fail: false, drop: false, draw: false, requests: [], deletes: [],
      vncHeads: 0, vncLoads: 0, upgrades: 0, activeSockets: 0, socketPaths: [],
    };
    const sockets = new Set();
    const wsSockets = new Set();
    let socketHost = '';
    const server = http.createServer(async (request, response) => {
      const url = new URL(request.url, 'http://preview.test');
      try {
        if (url.pathname === '/__state') {
          if (request.method === 'POST') {
            const body = await readBody(request);
            if (Array.isArray(body.sessions)) state.sessions = body.sessions;
            if (typeof body.fail === 'boolean') state.fail = body.fail;
            if (typeof body.drop === 'boolean') state.drop = body.drop;
            if (typeof body.draw === 'boolean') state.draw = body.draw;
            if (body.killSockets === true) {
              for (const socket of [...wsSockets]) socket.destroy();
            }
            return send(response, 200, { ok: true });
          }
          return send(response, 200, state);
        }
        if (url.pathname === '/__frame') return send(response, 200, { draw: state.draw });
        if (url.pathname === '/__reset' && request.method === 'POST') {
          state.requests = []; state.deletes = []; state.vncHeads = 0; state.vncLoads = 0;
          state.upgrades = 0; state.socketPaths = []; state.fail = false; state.drop = false; state.draw = false;
          return send(response, 200, { ok: true });
        }
        if (url.pathname === '/api/auth/me') return send(response, 200, { username: 'preview', role: 'admin' });
        if (url.pathname === '/api/manual-browser' && request.method === 'GET') {
          state.requests.push({ method: 'GET', path: url.pathname });
          return send(response, 200, { sessions: state.sessions });
        }
        if (url.pathname.startsWith('/api/manual-browser/') && request.method === 'DELETE') {
          const id = decodeURIComponent(url.pathname.split('/')[3] || '');
          state.requests.push({ method: 'DELETE', path: url.pathname });
          state.deletes.push(id);
          state.sessions = state.sessions.filter(session => session.id !== id);
          return send(response, 200, { ok: true });
        }
        if (url.pathname.startsWith('/api/tasks/') && request.method === 'GET') {
          const id = decodeURIComponent(url.pathname.split('/')[3] || '');
          return send(response, 200, {
            id, task_type: 'scrape', status: 'running', title: '桌面共享样本',
            manual_verification: { supported: true, enabled: true, timeout: 180 },
          });
        }
        if (url.pathname === '/google-browser/vnc.html') {
          if (request.method === 'HEAD') {
            state.vncHeads += 1;
            response.writeHead(200, { 'Content-Type': 'text/html' });
            return response.end();
          }
          state.vncLoads += 1;
          return send(response, 200, desktopPage(socketHost, state.fail, state.drop), 'text/html; charset=utf-8');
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
      wsSockets.add(socket);
      socket.on('close', () => {
        wsSockets.delete(socket);
        state.activeSockets = Math.max(0, state.activeSockets - 1);
      });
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
