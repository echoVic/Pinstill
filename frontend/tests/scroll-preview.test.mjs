import test from 'node:test';
import assert from 'node:assert/strict';
import { deferred, page, settle } from './harness.mjs';

const init = (sessionId, extra = {}) => ({
  sessionId,
  rect: { x: 40, y: 60, width: 320, height: 240 },
  auto: false,
  autoDenied: false,
  accessibilityGranted: false,
  ...extra,
});

const progress = (sessionId, overrides = {}) => ({
  sessionId,
  frames: 2,
  width: 720,
  height: 960,
  status: 'running',
  auto: false,
  previewUrl: 'shot://localhost/s/live-' + sessionId + '.jpg?v=2',
  previewCropped: false,
  previewVisible: true,
  ...overrides,
});

test('scroll preview ignores unannounced, stale numeric, and duplicate sessions, and resets on new session', () => {
  const p = page('scroll-preview');

  // Before init, progress must be ignored.
  p.emit('onScrollProgress', progress('scroll-1', { frames: 3 }));
  assert.equal(p.document.getElementById('previewFrames').textContent, '0 帧');
  assert.equal(p.document.getElementById('previewStage').hidden, true);

  // Older numeric session cannot replace newer session.
  p.emit('onScrollInit', init('scroll-2'));
  p.emit('onScrollProgress', progress('scroll-2', { frames: 4, previewUrl: 'shot://localhost/s/live-scroll-2.jpg?v=4' }));
  p.document.getElementById('previewImageB').fire('load');
  assert.equal(p.document.getElementById('previewStage').hidden, false);
  assert.equal(p.document.getElementById('previewFrames').textContent, '4 帧');

  p.emit('onScrollInit', init('scroll-1'));
  p.emit('onScrollInit', init('scroll-2'));
  assert.equal(p.run('sessionId'), 'scroll-2');
  assert.equal(p.document.getElementById('previewFrames').textContent, '4 帧');

  // Progress from wrong session cannot overwrite current state.
  p.emit('onScrollProgress', progress('scroll-1', { frames: 99, status: 'paused' }));
  assert.equal(p.document.getElementById('previewFrames').textContent, '4 帧');
  assert.equal(p.document.getElementById('previewStatus').textContent, '实时拼接中');

  // Newer session resets images and counters.
  p.emit('onScrollInit', init('scroll-3'));
  assert.equal(p.run('sessionId'), 'scroll-3');
  assert.equal(p.document.getElementById('previewFrames').textContent, '0 帧');
  assert.equal(p.document.getElementById('previewStage').hidden, true);
  assert.equal(p.document.getElementById('previewEmpty').hidden, false);
});

test('scroll preview double-buffers image loads, coalesces queued frames, and keeps prior frame on error', () => {
  const p = page('scroll-preview');
  p.emit('onScrollInit', init('scroll-1'));

  const imgA = p.document.getElementById('previewImageA');
  const imgB = p.document.getElementById('previewImageB');

  // Frame 1 starts loading on staging imgB.
  p.emit('onScrollProgress', progress('scroll-1', { frames: 1, previewUrl: 'shot://localhost/s/live.jpg?v=1' }));
  assert.equal(imgB.src, 'shot://localhost/s/live.jpg?v=1');
  assert.equal(p.document.getElementById('previewStage').hidden, true);

  // Frames 2 and 3 arrive while v=1 is still loading -> coalesces to v=3.
  p.emit('onScrollProgress', progress('scroll-1', { frames: 2, previewUrl: 'shot://localhost/s/live.jpg?v=2' }));
  p.emit('onScrollProgress', progress('scroll-1', { frames: 3, previewUrl: 'shot://localhost/s/live.jpg?v=3' }));
  assert.equal(imgB.src, 'shot://localhost/s/live.jpg?v=1');

  // v=1 finishes loading -> imgB becomes active, stage appears, imgA begins loading coalesced v=3.
  imgB.fire('load');
  assert.equal(p.document.getElementById('previewStage').hidden, false);
  assert.equal(p.document.getElementById('previewEmpty').hidden, true);
  assert.equal(imgB.classList.contains('is-staging'), false);
  assert.equal(imgA.classList.contains('is-staging'), true);
  assert.equal(imgA.src, 'shot://localhost/s/live.jpg?v=3');

  // Transient error on v=3 keeps imgB visible and active.
  imgA.fire('error');
  assert.equal(p.document.getElementById('previewStage').hidden, false);
  assert.equal(imgB.classList.contains('is-staging'), false);
  assert.equal(imgB.src, 'shot://localhost/s/live.jpg?v=1');

  // Next frame v=4 recovers cleanly onto imgA.
  p.emit('onScrollProgress', progress('scroll-1', { frames: 4, previewUrl: 'shot://localhost/s/live.jpg?v=4' }));
  assert.equal(imgA.src, 'shot://localhost/s/live.jpg?v=4');
  imgA.fire('load');
  assert.equal(imgA.classList.contains('is-staging'), false);
  assert.equal(imgB.classList.contains('is-staging'), true);
});

test('scroll preview follows the bottom edge and pauses follow when user scrolls up', () => {
  const p = page('scroll-preview');
  p.emit('onScrollInit', init('scroll-1'));
  const viewport = p.document.getElementById('previewViewport');
  const jump = p.document.getElementById('previewJumpBottom');

  viewport.clientHeight = 200;
  viewport.scrollHeight = 420;
  viewport.scrollTop = 0;

  // First load auto-scrolls to bottom.
  p.emit('onScrollProgress', progress('scroll-1', { frames: 1, previewUrl: 'shot://localhost/s/live.jpg?v=1' }));
  p.document.getElementById('previewImageB').fire('load');
  assert.equal(viewport.scrollTop, 420);
  assert.equal(jump.hidden, true);

  // User scrolls up to inspect earlier content.
  viewport.scrollTop = 80;
  viewport.fire('scroll');
  assert.equal(jump.hidden, false);

  // New frame arrives while scrolled up -> scrollTop is preserved, jump button stays visible.
  viewport.scrollHeight = 640;
  p.emit('onScrollProgress', progress('scroll-1', { frames: 2, previewUrl: 'shot://localhost/s/live.jpg?v=2' }));
  p.document.getElementById('previewImageA').fire('load');
  assert.equal(viewport.scrollTop, 80);
  assert.equal(jump.hidden, false);

  // Clicking jump-to-bottom restores follow mode and scrolls down.
  jump.click();
  assert.equal(viewport.scrollTop, 640);
  assert.equal(jump.hidden, true);

  // Scrolling up then back near the bottom also restores follow mode.
  viewport.scrollTop = 100;
  viewport.fire('scroll');
  assert.equal(jump.hidden, false);
  viewport.scrollTop = 430; // gap = 640 - 430 - 200 = 10 <= 20
  viewport.fire('scroll');
  assert.equal(jump.hidden, true);
});

test('scroll preview surfaces unaligned recovery hint and cropped-top notice', () => {
  const p = page('scroll-preview');
  p.emit('onScrollInit', init('scroll-1'));
  p.emit('onScrollProgress', progress('scroll-1', {
    frames: 18,
    width: 720,
    height: 11200,
    status: 'unaligned',
    previewCropped: true,
  }));

  assert.equal(p.document.getElementById('previewCropped').hidden, false);
  assert.equal(p.document.getElementById('previewStage').dataset.status, 'unaligned');
  assert.equal(p.document.getElementById('previewFooter').dataset.status, 'unaligned');
  assert.match(p.document.getElementById('previewStatus').textContent, /接不上/);
  assert.equal(p.document.getElementById('previewDims').textContent, '720 × 11200');
  assert.equal(p.document.getElementById('previewFrames').textContent, '18 帧');
});

test('preview hide button and control bar toggle synchronize visibility via bridge', async () => {
  const calls = [];
  const pPreview = page('scroll-preview', {
    bridge: { setScrollPreviewVisible: async (...args) => calls.push(['preview', ...args]) },
  });
  pPreview.emit('onScrollInit', init('scroll-7'));
  pPreview.document.getElementById('previewHide').click();
  await settle();
  assert.deepEqual(calls, [['preview', 'scroll-7', false]]);

  const toggle = deferred();
  const pControl = page('scroll', {
    bridge: { setScrollPreviewVisible: (...args) => { calls.push(['control', ...args]); return toggle.promise; } },
  });
  pControl.emit('onScrollInit', init('scroll-7'));
  const btn = pControl.document.querySelector('[data-scroll-action="preview"]');
  assert.equal(btn.getAttribute('aria-pressed'), 'true');

  pControl.document.getElementById('scrollBar').fire('click', { target: btn });
  toggle.resolve();
  await settle();
  assert.deepEqual(calls[1], ['control', 'scroll-7', false]);
  assert.equal(btn.getAttribute('aria-pressed'), 'false');

  // Progress update from Go keeps toggle state synced (e.g. if closed from preview window).
  pControl.emit('onScrollProgress', progress('scroll-7', { previewVisible: true }));
  assert.equal(btn.getAttribute('aria-pressed'), 'true');
});

test('scroll preview browser demo advances frames without native runtime', async () => {
  const p = page('scroll-preview', { bridge: { hasNative: false } });
  const id = p.run('sessionId');
  assert.match(id, /^demo-/);
  await p.tick(700);
  assert.equal(p.document.getElementById('previewFrames').textContent, '1 帧');
  assert.match(p.document.getElementById('previewImageB').src, /^data:image\/svg\+xml/);
});
