/**
 * Konfigurasi aplikasi untuk API e-TA (e-Tugas Akhir) FT UNMUL
 */
const path = require('path');
require('dotenv').config();

const defaultSessionFile = process.env.VERCEL
  ? ''
  : path.join(__dirname, '..', 'data', 'eta_session.json');
const envSessionFile = (process.env.E_TA_SESSION_FILE || '').trim();
const sessionFile = envSessionFile === 'false' || envSessionFile === 'off'
  ? ''
  : (envSessionFile || defaultSessionFile);

module.exports = {
  /** Base URL aplikasi e-TA */
  baseUrl: process.env.BASE_URL || 'https://e-office.ft.unmul.ac.id',

  /** Kredensial login (default untuk role Mahasiswa) */
  credentials: {
    userid: process.env.E_TA_USERID || '',
    password: process.env.E_TA_PASSWORD || '',
    role: process.env.E_TA_ROLE || 'Mahasiswa',
  },

  /** Cookie session hasil login manual di browser (bypass kebutuhan login otomatis saat Turnstile aktif) */
  sessionCookie: process.env.E_TA_COOKIE || '',
  /** Secret opsional untuk mengamankan endpoint POST /api/session */
  sessionSecret: process.env.E_TA_SESSION_SECRET || '',
  /** Lokasi penyimpanan cookie session yang sudah ter-rotasi agar bertahan antar restart (kosong = nonaktif) */
  sessionFile,
  /** Interval keep-alive session (ms), default 45 menit (0 = nonaktif) */
  sessionKeepAliveMs: parseInt(process.env.E_TA_KEEPALIVE_MS || '2700000', 10),

  /** Server API */
  api: {
    port: parseInt(process.env.API_PORT || '3001', 10),
  },

  /** Notifikasi Telegram (perubahan jadwal). Kosongkan botToken/chatId untuk menonaktifkan. */
  notifier: {
    botToken: process.env.TELEGRAM_BOT_TOKEN || '',
    chatId: process.env.TELEGRAM_CHAT_ID || '',
    // Interval pengecekan perubahan jadwal (ms). Default 15 menit.
    intervalMs: parseInt(process.env.NOTIFY_INTERVAL_MS || '900000', 10),
  },

  /** Bot Telegram (webhook untuk Vercel / polling untuk VPS & Coolify). */
  bot: {
    botToken: process.env.TELEGRAM_BOT_TOKEN || '',
    // Kunci untuk memverifikasi webhook (harus sama dengan yang dipakai saat setWebhook).
    secret: process.env.TELEGRAM_WEBHOOK_SECRET || '',
    // Polling aktif secara default di server persisten kecuali diset 'false'.
    polling: process.env.TELEGRAM_POLLING !== 'false',
  },

  /** Timeout HTTP (ms) */
  timeout: parseInt(process.env.HTTP_TIMEOUT || '15000', 10),
};