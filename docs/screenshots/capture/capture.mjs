#!/usr/bin/env node
// Regenerates the documentation screenshots listed in shots.json.
//
// Drives a locally installed Chrome over the DevTools protocol (Node's
// built-in WebSocket, no npm dependencies): opens each dashboard of a
// running owl, applies theme and time range, scrolls to the requested
// position, captures it, wraps it in frame.html and writes the PNG to
// docs/screenshots/.
//
// Usage: node docs/screenshots/capture/capture.mjs [file.png ...]
//   OWL_URL  owl to capture (default http://localhost:9090)
//   CHROME   Chrome / Chromium binary (default: platform location)

import { spawn } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const outDir = join(here, '..');
const config = JSON.parse(readFileSync(join(here, 'shots.json'), 'utf8'));
const base = (process.env.OWL_URL || 'http://localhost:9090').replace(/\/$/, '');

// Frame geometry, matching frame.html: window offset, title bar, margins.
// The margins are wider than the window shadow (18px offset + 40px blur)
// so it fades out before the image edge.
const FRAME = { width: 1240, top: 40, bar: 47, bottom: 90 };
const DPR = 2;

function chromePath() {
  if (process.env.CHROME) return process.env.CHROME;
  if (process.platform === 'darwin') {
    return '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
  }
  return 'google-chrome';
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// launchChrome starts a headless Chrome and returns its browser-level
// DevTools WebSocket URL plus a cleanup function.
async function launchChrome() {
  const profile = mkdtempSync(join(tmpdir(), 'owl-shots-'));
  const proc = spawn(
    chromePath(),
    [
      '--headless=new',
      '--remote-debugging-port=0',
      `--user-data-dir=${profile}`,
      '--hide-scrollbars',
      '--no-first-run',
      '--no-default-browser-check',
      'about:blank',
    ],
    { stdio: ['ignore', 'ignore', 'pipe'] },
  );
  const wsURL = await new Promise((resolve, reject) => {
    let buf = '';
    proc.stderr.on('data', (d) => {
      buf += d;
      const m = buf.match(/DevTools listening on (ws:\/\/\S+)/);
      if (m) resolve(m[1]);
    });
    proc.on('exit', (code) => reject(new Error(`chrome exited (${code})`)));
    setTimeout(() => reject(new Error('chrome did not start')), 15000);
  });
  return {
    wsURL,
    async close() {
      const exited = new Promise((r) => proc.once('exit', r));
      proc.kill();
      await exited;
      // Chrome helpers may still be flushing the profile: retry, then give up quietly.
      try {
        rmSync(profile, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
      } catch (_e) {
        /* temp dir, the OS cleans it */
      }
    },
  };
}

// connect opens the DevTools socket and returns a send(method, params,
// sessionId) function plus a waiter for one-off events.
async function connect(wsURL) {
  const ws = new WebSocket(wsURL);
  await new Promise((r, j) => {
    ws.onopen = r;
    ws.onerror = j;
  });
  let nextId = 0;
  const pending = new Map();
  const listeners = [];
  ws.onmessage = (msg) => {
    const m = JSON.parse(msg.data);
    if (m.id !== undefined && pending.has(m.id)) {
      const { resolve, reject } = pending.get(m.id);
      pending.delete(m.id);
      if (m.error) reject(new Error(m.error.message));
      else resolve(m.result);
      return;
    }
    for (const l of listeners.slice()) l(m);
  };
  return {
    send(method, params = {}, sessionId) {
      const id = ++nextId;
      ws.send(JSON.stringify({ id, method, params, sessionId }));
      return new Promise((resolve, reject) => pending.set(id, { resolve, reject }));
    },
    once(method, sessionId) {
      return new Promise((resolve) => {
        const l = (m) => {
          if (m.method === method && m.sessionId === sessionId) {
            listeners.splice(listeners.indexOf(l), 1);
            resolve(m.params);
          }
        };
        listeners.push(l);
      });
    },
    close: () => ws.close(),
  };
}

// openPage creates a tab and returns helpers bound to its session.
async function openPage(cdp) {
  const { targetId } = await cdp.send('Target.createTarget', { url: 'about:blank' });
  const { sessionId } = await cdp.send('Target.attachToTarget', { targetId, flatten: true });
  const send = (m, p) => cdp.send(m, p, sessionId);
  await send('Page.enable');
  return {
    send,
    async size(width, height, scale) {
      await send('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: scale,
        mobile: false,
      });
    },
    async goto(url) {
      const loaded = cdp.once('Page.loadEventFired', sessionId);
      await send('Page.navigate', { url });
      await loaded;
    },
    async eval(expression) {
      const r = await send('Runtime.evaluate', {
        expression,
        awaitPromise: true,
        returnByValue: true,
      });
      if (r.exceptionDetails)
        throw new Error(r.exceptionDetails.exception?.description || 'eval failed');
      return r.result.value;
    },
    async png() {
      const { data } = await send('Page.captureScreenshot', { format: 'png' });
      return data;
    },
    close: () => cdp.send('Target.closeTarget', { targetId }),
  };
}

// Waits until every chart panel has drawn something (series or the
// "No data" label), then lets transitions settle.
const WAIT_CHARTS = `(async () => {
  const done = () => [...document.querySelectorAll('.panel__chart')]
    .every((c) => c.querySelector('path, .empty-label'));
  for (let i = 0; i < 100 && !done(); i++) await new Promise((r) => setTimeout(r, 150));
  await new Promise((r) => setTimeout(r, 600));
  return done();
})()`;

function scrollExpr(position) {
  if (position === 'top') return 'window.scrollTo(0, 0); true';
  if (position?.panelBottom) {
    const title = JSON.stringify(position.panelBottom.toLowerCase());
    return `(() => {
      const p = [...document.querySelectorAll('.panel')]
        .find((el) => el.innerText.toLowerCase().includes(${title}));
      if (!p) throw new Error('panel not found: ' + ${title});
      window.scrollTo(0, p.getBoundingClientRect().bottom + scrollY - innerHeight + 24);
      return true;
    })()`;
  }
  throw new Error(`unknown position ${JSON.stringify(position)}`);
}

// hover fires a mousemove over a panel's chart so its tooltip shows:
// {"panel": "<title>", "x": 0..1, "y": 0..1} as fractions of the chart.
async function hover(page, spec) {
  const title = JSON.stringify(spec.panel.toLowerCase());
  await page.eval(`(() => {
    const p = [...document.querySelectorAll('.panel')]
      .find((el) => el.innerText.toLowerCase().includes(${title}));
    if (!p) throw new Error('panel not found: ' + ${title});
    const c = p.querySelector('.panel__chart');
    const r = c.getBoundingClientRect();
    c.dispatchEvent(new MouseEvent('mousemove', {
      clientX: r.left + r.width * ${spec.x ?? 0.5},
      clientY: r.top + r.height * ${spec.y ?? 0.5},
      bubbles: true,
    }));
    return true;
  })()`);
  await sleep(200);
}

async function captureShot(cdp, shot) {
  const { width, height } = config.viewport;
  const page = await openPage(cdp);
  try {
    await page.size(width, height, DPR);
    await page.send('Page.addScriptToEvaluateOnNewDocument', {
      source: `try {
        localStorage.setItem('owl-theme', ${JSON.stringify(shot.theme || 'light')});
        localStorage.setItem('owl-range', ${JSON.stringify(shot.range || '15m')});
        sessionStorage.removeItem('owl-anchor');
      } catch (_e) {}`,
    });
    await page.goto(base + shot.path);
    if (!(await page.eval(WAIT_CHARTS))) console.warn(`  ${shot.file}: some panels never rendered`);

    let cssHeight = height;
    if (shot.position === 'full') {
      cssHeight = await page.eval('document.documentElement.scrollHeight');
      await page.size(width, cssHeight, DPR);
      await page.eval(WAIT_CHARTS);
    } else {
      await page.eval(scrollExpr(shot.position));
      await sleep(300);
    }
    if (shot.hover) await hover(page, shot.hover);
    const raw = await page.png();

    // Wrap the capture in the browser frame.
    const frameHeight = FRAME.top + FRAME.bar + cssHeight + FRAME.bottom;
    await page.size(FRAME.width, frameHeight, 1);
    // Transparent canvas: the shadow blends into whatever page (docs
    // site or GitHub, light or dark) shows the image.
    await page.send('Emulation.setDefaultBackgroundColorOverride', {
      color: { r: 0, g: 0, b: 0, a: 0 },
    });
    await page.goto(pathToFileURL(join(here, 'frame.html')).href);
    await page.eval(`(async () => {
      document.getElementById('url').textContent = ${JSON.stringify(config.urlLabel + shot.path)};
      const img = document.getElementById('shot');
      img.src = 'data:image/png;base64,${raw}';
      await img.decode();
      return true;
    })()`);
    writeFileSync(join(outDir, shot.file), Buffer.from(await page.png(), 'base64'));
  } finally {
    await page.close();
  }
}

async function main() {
  const only = process.argv.slice(2);
  const shots = config.shots.filter((s) => only.length === 0 || only.includes(s.file));
  if (shots.length === 0) throw new Error(`no shots match ${only.join(', ')}`);

  try {
    await fetch(`${base}/`);
  } catch {
    throw new Error(`owl is not reachable at ${base} (set OWL_URL)`);
  }

  const chrome = await launchChrome();
  const cdp = await connect(chrome.wsURL);
  try {
    for (const shot of shots) {
      console.log(`${shot.file} ← ${base}${shot.path} (${shot.theme}, ${shot.range})`);
      await captureShot(cdp, shot);
    }
  } finally {
    cdp.close();
    await chrome.close();
  }
}

main().catch((err) => {
  console.error(err.message);
  process.exit(1);
});
