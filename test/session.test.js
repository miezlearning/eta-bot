const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');

const {
  createAxiosInstance,
  login,
  extractCsrfToken,
  isLoginPage,
  hasTurnstile,
  applySessionCookie,
} = require('../src/eta/client');
const { EtaService } = require('../src/eta/service');

const LEGACY_LOGIN_HTML = `
<html><body>
  <form action="/user/proses_login_eta" method="POST">
    <input type="hidden" name="_token" value="legacy-csrf-123">
    <p>Masukkan Akun AIS</p>
  </form>
</body></html>
`;

const SPA_TURNSTILE_HTML = `
<!DOCTYPE html>
<html>
<head>
  <script src="https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit" async defer></script>
</head>
<body>
  <div id="eta-login-root"></div>
  <script id="eta-config" type="application/json">{"actionUrl":"https:\\/\\/e-office.ft.unmul.ac.id\\/user\\/proses_login_eta","csrfToken":"spa-csrf-456","turnstileSiteKey":"0x4AAAAAAGJ9hzlLS_DdaHqQ"}</script>
</body>
</html>
`;

const DASHBOARD_HTML = `
<html><body>
  <div class="content">Selamat Datang, Mahasiswa FT Unmul</div>
  <script>var events = [];</script>
</body></html>
`;

function startMockServer(handler) {
  return new Promise((resolve) => {
    const server = http.createServer(handler);
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      resolve({
        baseUrl: `http://127.0.0.1:${port}`,
        close: () => new Promise((res) => server.close(res)),
      });
    });
  });
}

test('extractCsrfToken mendukung input form lama dan eta-config SPA baru', () => {
  assert.equal(extractCsrfToken(LEGACY_LOGIN_HTML), 'legacy-csrf-123');
  assert.equal(extractCsrfToken(SPA_TURNSTILE_HTML), 'spa-csrf-456');
  assert.equal(extractCsrfToken(DASHBOARD_HTML), null);
});

test('isLoginPage dan hasTurnstile mendeteksi halaman login lama, SPA Turnstile, dan dashboard terautentikasi', () => {
  assert.equal(isLoginPage(LEGACY_LOGIN_HTML), true);
  assert.equal(isLoginPage(SPA_TURNSTILE_HTML), true);
  assert.equal(isLoginPage(DASHBOARD_HTML), false);

  assert.equal(hasTurnstile(LEGACY_LOGIN_HTML), false);
  assert.equal(hasTurnstile(SPA_TURNSTILE_HTML), true);
  assert.equal(hasTurnstile(DASHBOARD_HTML), false);
});

test('login() melempar error Turnstile tanpa mengirim POST /user/proses_login_eta', async () => {
  let postLoginCalled = false;
  const srv = await startMockServer((req, res) => {
    if (req.url === '/e-ta') {
      res.writeHead(200, { 'Content-Type': 'text/html' });
      res.end(SPA_TURNSTILE_HTML);
      return;
    }
    if (req.url === '/user/proses_login_eta') {
      postLoginCalled = true;
    }
    res.writeHead(404);
    res.end();
  });

  try {
    const client = createAxiosInstance(srv.baseUrl);
    await assert.rejects(
      () => login(client, { userid: 'u', password: 'p', role: 'Mahasiswa' }),
      /Turnstile/i,
    );
    assert.equal(postLoginCalled, false);
  } finally {
    await srv.close();
  }
});

test('applySessionCookie menangani raw base64 ==, key=value, Cookie header, dan atribut Set-Cookie', async () => {
  const baseUrl = 'http://127.0.0.1:3999';

  const c1 = createAxiosInstance(baseUrl);
  assert.equal(applySessionCookie(c1, 'abc123def==', baseUrl), 1);
  assert.equal(await c1._jar.getCookieString(baseUrl), 'laravel_session=abc123def==');

  const c2 = createAxiosInstance(baseUrl);
  assert.equal(applySessionCookie(c2, 'laravel_session=tok==', baseUrl), 1);
  assert.equal(await c2._jar.getCookieString(baseUrl), 'laravel_session=tok==');

  const c3 = createAxiosInstance(baseUrl);
  assert.equal(
    applySessionCookie(c3, 'Cookie: XSRF-TOKEN=xsrf1==; laravel_session=sess2==', baseUrl),
    2,
  );
  const str3 = await c3._jar.getCookieString(baseUrl);
  assert.match(str3, /XSRF-TOKEN=xsrf1==/);
  assert.match(str3, /laravel_session=sess2==/);

  const c4 = createAxiosInstance(baseUrl);
  assert.equal(
    applySessionCookie(
      c4,
      'laravel_session=sess3==; Path=/; HttpOnly; SameSite=Lax; Max-Age=7200',
      baseUrl,
    ),
    1,
  );
  assert.equal(await c4._jar.getCookieString(baseUrl), 'laravel_session=sess3==');
});

test('EtaService connect via sessionCookie, rotasi cookie, pertahankan sesi saat cookie baru invalid, dan tangani kadaluarsa', async () => {
  let activeSession = 'valid-v1==';
  let expireAll = false;

  const srv = await startMockServer((req, res) => {
    const cookie = req.headers.cookie || '';
    const isValid = !expireAll && cookie.includes(`laravel_session=${activeSession}`);

    if (req.url === '/mahasiswa/e-ta/index') {
      if (isValid) {
        activeSession = 'valid-v2==';
        res.writeHead(200, {
          'Content-Type': 'text/html',
          'Set-Cookie': `laravel_session=${activeSession}; Path=/; HttpOnly`,
        });
        res.end(DASHBOARD_HTML);
      } else {
        res.writeHead(302, { Location: '/e-ta' });
        res.end();
      }
      return;
    }

    if (req.url === '/e-ta') {
      res.writeHead(200, { 'Content-Type': 'text/html' });
      res.end(SPA_TURNSTILE_HTML);
      return;
    }

    if (req.url === '/mahasiswa/e-ta/lihat_jadwal_skripsi') {
      if (isValid) {
        res.writeHead(200, { 'Content-Type': 'text/html' });
        res.end(DASHBOARD_HTML);
      } else {
        // Simulasi redirect axios ke /e-ta (mengembalikan 200 halaman login SPA)
        res.writeHead(302, { Location: '/e-ta' });
        res.end();
      }
      return;
    }

    res.writeHead(404);
    res.end();
  });

  try {
    const svc = new EtaService({}, {
      baseUrl: srv.baseUrl,
      sessionCookie: 'valid-v1==',
      sessionFile: '',
    });
    await svc.connect();
    assert.equal(svc.connected, true);
    assert.equal(svc.authMode, 'cookie');
    assert.equal(svc.lastError, null);
    // Pastikan Set-Cookie ter-rotasi ke valid-v2== di jar
    assert.match(await svc.client._jar.getCookieString(srv.baseUrl), /laravel_session=valid-v2==/);

    // Cookie baru yang salah tidak boleh memutus session aktif
    await assert.rejects(
      () => svc.setSessionCookie('wrong-cookie=='),
      /tidak valid|kadaluarsa/i,
    );
    assert.equal(svc.connected, true);
    assert.match(await svc.client._jar.getCookieString(srv.baseUrl), /laravel_session=valid-v2==/);

    // Permintaan dengan session aktif berhasil
    const dash = await svc.dashboard();
    assert.ok(Array.isArray(dash.jadwal));

    // Saat sesi di server kadaluarsa (redirect ke SPA login), _get menandai connected=false & melempar error jelas
    expireAll = true;
    await assert.rejects(
      () => svc._get('/mahasiswa/e-ta/lihat_jadwal_skripsi'),
      /Session e-TA kadaluarsa/i,
    );
    assert.equal(svc.connected, false);
    assert.match(svc.lastError, /Session e-TA kadaluarsa/i);
  } finally {
    await srv.close();
  }
});

test('EtaService persistensi cookie ke disk, pemulihan saat restart, fallback E_TA_COOKIE, dan keepAliveOnce', async () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'eta-sess-'));
  const sessionFile = path.join(tmpDir, 'eta_session.json');
  let validToken = 's-init==';
  let nextRotation = 's-rot-1==';
  let forceExpire = false;

  const srv = await startMockServer((req, res) => {
    const cookie = req.headers.cookie || '';
    const isOk = !forceExpire && cookie.includes(`laravel_session=${validToken}`);

    if (req.url === '/mahasiswa/e-ta/index') {
      if (isOk) {
        if (nextRotation) {
          validToken = nextRotation;
          nextRotation = '';
          res.writeHead(200, {
            'Content-Type': 'text/html',
            'Set-Cookie': `laravel_session=${validToken}; Path=/; HttpOnly`,
          });
        } else {
          res.writeHead(200, { 'Content-Type': 'text/html' });
        }
        res.end(DASHBOARD_HTML);
      } else {
        res.writeHead(302, { Location: '/e-ta' });
        res.end();
      }
      return;
    }

    if (req.url === '/e-ta') {
      res.writeHead(200, { 'Content-Type': 'text/html' });
      res.end(SPA_TURNSTILE_HTML);
      return;
    }

    res.writeHead(404);
    res.end();
  });

  try {
    // 1. Connect awal merotasi s-init== -> s-rot-1== dan menyimpannya ke sessionFile.
    const svc1 = new EtaService({}, {
      baseUrl: srv.baseUrl,
      sessionCookie: 's-init==',
      sessionFile,
    });
    await svc1.connect();
    assert.equal(svc1.connected, true);
    const saved1 = JSON.parse(fs.readFileSync(sessionFile, 'utf8'));
    assert.match(saved1.cookie, /laravel_session=s-rot-1==/);

    // 2. Simulasi restart: sessionFile (s-rot-1==) diprioritaskan di atas E_TA_COOKIE lama (s-init==).
    nextRotation = 's-rot-2==';
    const svc2 = new EtaService({}, {
      baseUrl: srv.baseUrl,
      sessionCookie: 's-init==',
      sessionFile,
    });
    await svc2.connect();
    assert.equal(svc2.connected, true);
    const saved2 = JSON.parse(fs.readFileSync(sessionFile, 'utf8'));
    assert.match(saved2.cookie, /laravel_session=s-rot-2==/);

    // 3. keepAliveOnce memperpanjang/merotasi cookie saat aktif.
    nextRotation = 's-rot-3==';
    const alive = await svc2.keepAliveOnce();
    assert.equal(alive, true);
    assert.ok(svc2.lastKeepAliveAt);
    const saved3 = JSON.parse(fs.readFileSync(sessionFile, 'utf8'));
    assert.match(saved3.cookie, /laravel_session=s-rot-3==/);

    // 4. Jika sessionFile berisi cookie basi dan E_TA_COOKIE baru valid, connect() fallback ke E_TA_COOKIE dan menimpa file.
    fs.writeFileSync(sessionFile, JSON.stringify({ cookie: 'laravel_session=stale==' }), 'utf8');
    validToken = 'fresh-env==';
    nextRotation = 'fresh-rot==';
    const svc3 = new EtaService({}, {
      baseUrl: srv.baseUrl,
      sessionCookie: 'fresh-env==',
      sessionFile,
    });
    await svc3.connect();
    assert.equal(svc3.connected, true);
    const saved4 = JSON.parse(fs.readFileSync(sessionFile, 'utf8'));
    assert.match(saved4.cookie, /laravel_session=fresh-rot==/);

    // 5. Saat server memutus sesi, keepAliveOnce() menandai connected=false dan mengisi lastError.
    forceExpire = true;
    const stillAlive = await svc3.keepAliveOnce();
    assert.equal(stillAlive, false);
    assert.equal(svc3.connected, false);
    assert.match(svc3.lastError, /kadaluarsa/i);
  } finally {
    await srv.close();
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});
