/**
 * Client session untuk sistem e-TA (e-Tugas Akhir) FT Unmul.
 *
 * Menangani login dan request HTTP ke aplikasi Laravel yang live,
 * mempertahankan cookie/session dan token CSRF di dalam memori.
 */
const axios = require('axios');
const tough = require('tough-cookie');
const config = require('../config');

const BASE = config.baseUrl;

/** Ambil token CSRF `_token` dari halaman HTML (form input lama maupun config JSON SPA baru). */
function extractCsrfToken(html) {
  if (typeof html !== 'string') return null;
  const m = html.match(/name=["']?_token["']?\s+value=["']([^"']+)["']/i)
        || html.match(/value=["']([^"']+)["']\s+name=["']?_token["']/i);
  if (m) return m[1];

  const cfgMatch = html.match(/<script[^>]*id=["']eta-config["'][^>]*>([\s\S]*?)<\/script>/i);
  if (cfgMatch) {
    try {
      const cfg = JSON.parse(cfgMatch[1]);
      if (cfg && typeof cfg.csrfToken === 'string' && cfg.csrfToken) {
        return cfg.csrfToken;
      }
    } catch (_) {}
  }
  const jsonToken = html.match(/"csrfToken"\s*:\s*"([^"]+)"/);
  return jsonToken ? jsonToken[1] : null;
}

/** Deteksi apakah HTML adalah halaman login e-TA (versi lama maupun SPA baru). */
function isLoginPage(html) {
  return typeof html === 'string'
    && /id=["']eta-login-root["']|id=["']eta-config["']|proses_login_eta|Masukkan Akun AIS/i.test(html);
}

/** Deteksi apakah halaman login dilindungi Cloudflare Turnstile. */
function hasTurnstile(html) {
  return typeof html === 'string'
    && (/challenges\.cloudflare\.com\/turnstile/i.test(html)
      || /"turnstileSiteKey"\s*:\s*"[^"]+"/.test(html));
}

/** Helper: resolve URL absolut dari config axios (karena config.url path relatif). */
function resolveUrl(config) {
  return new URL(config.url || '', config.baseURL || '').toString();
}

/**
 * Membuat instance axios dengan jar cookie untuk mengelola session.
 */
function createAxiosInstance(baseUrl = BASE, opts = {}) {
  const jar = new tough.CookieJar();
  const client = axios.create({
    baseURL: baseUrl,
    timeout: config.timeout,
    maxRedirects: 5,
    headers: {
      'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36',
      'Accept': 'text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8',
      'Accept-Language': 'id,en-US;q=0.9,en;q=0.8',
    },
    withCredentials: true,
  });

  client._jar = jar;
  client._baseUrl = baseUrl;

  // Request interceptor: kirim cookie dari jar.
  client.interceptors.request.use(async (c) => {
    const fullUrl = resolveUrl(c);
    const cookieHeader = await jar.getCookieString(fullUrl);
    if (cookieHeader) {
      c.headers = c.headers || {};
      c.headers.Cookie = cookieHeader;
    }
    return c;
  });

  // Response interceptor: simpan cookie dari Set-Cookie ke jar.
  client.interceptors.response.use((res) => {
    const setCookies = res.headers['set-cookie'];
    if (setCookies && setCookies.length) {
      setCookies.forEach((sc) => {
        const fullUrl = resolveUrl(res.config);
        jar.setCookieSync(sc, fullUrl, { ignoreError: true });
      });
      if (typeof opts.onCookieUpdate === 'function') {
        try {
          opts.onCookieUpdate(jar.getCookieStringSync(baseUrl));
        } catch (_) {}
      }
    }
    return res;
  });

  return client;
}

/**
 * Mengekspor header Cookie aktif dari jar milik client.
 */
function exportSessionCookie(client, baseUrl = client?._baseUrl || BASE) {
  if (!client || !client._jar) return '';
  return client._jar.getCookieStringSync(baseUrl);
}

const COOKIE_ATTR_NAMES = new Set([
  'path',
  'domain',
  'expires',
  'max-age',
  'samesite',
  'priority',
  'partitioned',
]);

/**
 * Memasukkan cookie session manual (header `Cookie`, `Set-Cookie`, atau nilai mentah `laravel_session`)
 * ke dalam jar cookie milik client.
 * @returns {number} jumlah cookie yang berhasil dipasang.
 */
function applySessionCookie(client, rawCookie, baseUrl = client._baseUrl || BASE) {
  if (!client || !client._jar || typeof rawCookie !== 'string') return 0;
  let str = rawCookie.trim().replace(/^cookie\s*:/i, '').trim();
  if (!str) return 0;

  let count = 0;
  if (/\blaravel_session\s*=/i.test(str) || /\bXSRF-TOKEN\s*=/i.test(str) || str.includes(';')) {
    for (const rawPart of str.split(';')) {
      const part = rawPart.trim();
      const eqIdx = part.indexOf('=');
      if (eqIdx <= 0) continue;
      const name = part.slice(0, eqIdx).trim();
      const value = part.slice(eqIdx + 1).trim();
      if (!name || COOKIE_ATTR_NAMES.has(name.toLowerCase())) continue;
      client._jar.setCookieSync(`${name}=${value}; Path=/`, baseUrl, { ignoreError: true });
      count++;
    }
  } else {
    client._jar.setCookieSync(`laravel_session=${str}; Path=/`, baseUrl, { ignoreError: true });
    count = 1;
  }
  return count;
}

/**
 * Memverifikasi apakah cookie session di client masih aktif (tidak di-redirect ke halaman login).
 * @returns {Promise<boolean>}
 */
async function verifySession(client) {
  const res = await client.get('/mahasiswa/e-ta/index', {
    maxRedirects: 0,
    validateStatus: () => true,
  });
  return res.status === 200 && typeof res.data === 'string' && !isLoginPage(res.data);
}

/**
 * Melakukan login ke sistem e-TA.
 * @param {{userid,password,role}} cred
 * @returns {Promise<boolean>} true jika berhasil login.
 */
async function login(client, cred = config.credentials) {
  // 1. GET halaman login untuk dapat CSRF token (dan deteksi Turnstile).
  const loginPage = await client.get('/e-ta');
  if (hasTurnstile(loginPage.data)) {
    throw new Error(
      'Halaman login e-TA dilindungi Cloudflare Turnstile sehingga login otomatis tidak dapat dilakukan. Login manual di browser lalu set E_TA_COOKIE atau kirim ke POST /api/session.'
    );
  }
  const token = extractCsrfToken(loginPage.data);
  if (!token) throw new Error('Gagal mengambil token CSRF dari halaman login');

  // 2. POST kredensial ke proses_login_eta dengan urlencoded.
  const body = new URLSearchParams();
  body.set('_token', token);
  body.set('userid2', cred.userid);
  body.set('password', cred.password);
  body.set('role', cred.role || 'Mahasiswa');

  const res = await client.post('/user/proses_login_eta', body.toString(), {
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
    maxRedirects: 0, // tangani redirect manual
    validateStatus: () => true,
  });

  // Setelah login biasanya redirect ke dashboard (302) dengan Location.
  const loc = res.headers.location || '';
  const success = res.status === 302 && loc.includes('/mahasiswa/e-ta/')
                  || res.status === 200 && (res.data.includes('Selamat Datang') || res.data.includes('Mahasiswa FT Unmul'));

  return success;
}

module.exports = {
  createAxiosInstance,
  login,
  extractCsrfToken,
  resolveUrl,
  isLoginPage,
  hasTurnstile,
  applySessionCookie,
  exportSessionCookie,
  verifySession,
};