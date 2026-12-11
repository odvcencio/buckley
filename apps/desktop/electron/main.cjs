const { app, BrowserWindow } = require('electron');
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
  backendProcess = spawn(BUCKLEY_BIN, args, { stdio: 'inherit' });
  backendProcess.on('exit', (code, signal) => {
    const exitLabel = signal ?? code ?? 'unknown';
    console.log(`[buckley] backend exited (${exitLabel})`);
    backendProcess = undefined;
  });
  backendProcess.on('error', (err) => {
    console.error('[buckley] failed to launch backend', err);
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
  await waitForBackendImpl({ timeoutMs, hostname: bindInfo.host, port: bindInfo.port, enabled: SPAWN_BACKEND });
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
    await waitForBackend();
  }

  await mainWindow.loadURL(UI_URL);
}

app.on('ready', async () => {
  startBackend();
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
