const { app, BrowserWindow, dialog } = require('electron');
const fs = require('node:fs');
const { parseBind, formatHost, normalizeURL, waitForBackend: waitForBackendImpl } = require('./backend.cjs');
const path = require('node:path');
const { spawn } = require('node:child_process');

let backendProcess;

const IPC_BIND = process.env.BUCKLEY_IPC_BIND || '127.0.0.1:4488';
const AUTH_TOKEN = process.env.BUCKLEY_IPC_TOKEN || '';
const BUCKLEY_BIN = resolveBuckleyBin(process.env.BUCKLEY_BIN);
const bindInfo = parseBind(IPC_BIND);
const DEFAULT_UI_URL = `http://${formatHost(bindInfo.host)}:${bindInfo.port}`;
const UI_URL = normalizeURL(process.env.BUCKLEY_UI_URL || DEFAULT_UI_URL);
const SPAWN_BACKEND = process.env.BUCKLEY_SPAWN_BACKEND !== '0';

function startBackend() {
  if (!SPAWN_BACKEND) {
    return;
  }
  if (backendProcess) {
    return;
  }
  const args = ['serve', '--bind', IPC_BIND, '--browser'];
  if (AUTH_TOKEN) {
    args.push('--auth-token', AUTH_TOKEN);
  }
  const child = spawn(BUCKLEY_BIN, args, { stdio: 'inherit' });
  backendProcess = child;
  const clearIfCurrent = () => { if (backendProcess === child) backendProcess = undefined; };
  child.on('exit', (code, signal) => {
    const exitLabel = signal ?? code ?? 'unknown';
    console.log(`[buckley] backend exited (${exitLabel})`);
    clearIfCurrent();
  });
  child.on('error', (err) => {
    console.error('[buckley] failed to launch backend', err);
    clearIfCurrent();
  });
}

function stopBackend() {
  if (!SPAWN_BACKEND) {
    return;
  }
  if (backendProcess && !backendProcess.killed) {
    backendProcess.kill('SIGTERM');
  }
}

let mainWindow;

function resolveBuckleyBin(explicitPath) {
  const trimmed = typeof explicitPath === 'string' ? explicitPath.trim() : '';
  if (trimmed) {
    return trimmed;
  }

  const binaryName = process.platform === 'win32' ? 'buckley.exe' : 'buckley';
  const candidates = [
    process.resourcesPath ? path.join(process.resourcesPath, binaryName) : '',
    path.join(__dirname, '..', 'dist', binaryName),
  ];

  for (const candidate of candidates) {
    if (!candidate) {
      continue;
    }
    try {
      if (fs.statSync(candidate).isFile()) {
        return candidate;
      }
    } catch {
      // Ignore missing candidates.
    }
  }

  return binaryName;
}

async function waitForBackend(timeoutMs = 15000) {
  return waitForBackendImpl({ timeoutMs, hostname: bindInfo.host, port: bindInfo.port, enabled: SPAWN_BACKEND });
}

async function waitForBackendWithPrompt(win) {
  for (;;) {
    startBackend();
    const result = await waitForBackend();
    if (result.status === 'ready' || result.status === 'disabled') return true;
    if (!win || win.isDestroyed()) return false;
    const detail = result.statusCode === 200 ? 'Backend returned HTTP 200 with an unexpected health response.' : result.statusCode ? `Backend returned unexpected status ${result.statusCode}.` : 'Backend did not become ready in time.';
    const { response } = await dialog.showMessageBox(win, {
      type: 'warning',
      buttons: ['Retry', 'Quit'],
      defaultId: 0,
      cancelId: 1,
      title: 'Buckley backend unavailable',
      message: 'Buckley backend unavailable',
      detail,
    });
    if (!win || win.isDestroyed()) return false;
    if (response !== 0) { app.quit(); return false; }
  }
}

async function createWindow() {
  mainWindow = new BrowserWindow({
    width: 1400,
    height: 900,
    minWidth: 1024,
    minHeight: 720,
    backgroundColor: '#05070f',
    title: 'Buckley Desktop',
    webPreferences: {
      contextIsolation: true,
    },
  });

  if (SPAWN_BACKEND) {
    const ready = await waitForBackendWithPrompt(mainWindow);
    if (!ready || !mainWindow || mainWindow.isDestroyed()) return;
  }

  if (!mainWindow || mainWindow.isDestroyed()) return;
  await mainWindow.loadURL(UI_URL);
}

app.on('ready', async () => {
  await createWindow();
});

app.on('window-all-closed', () => {
  if (process.platform !== 'darwin') {
    app.quit();
  }
});

app.on('before-quit', () => {
  stopBackend();
});

app.on('activate', async () => {
  if (BrowserWindow.getAllWindows().length === 0) {
    await createWindow();
  }
});

process.on('exit', stopBackend);
process.on('SIGINT', () => {
  stopBackend();
  process.exit(0);
});
process.on('SIGTERM', () => {
  stopBackend();
  process.exit(0);
});
