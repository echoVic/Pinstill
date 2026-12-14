// The live scrolling-capture preview window.
//
// Displays the downscaled stitched long image incrementally as Go emits
// `scroll:init` and `scroll:progress` events. Uses two alternating <img>
// elements so new frames never flicker or blank out the current view, and
// automatically follows the bottom edge unless the user scrolls up to inspect
// earlier content.

import {
  finishScroll,
  hasNative,
  onScrollInit,
  onScrollProgress,
  setScrollPreviewVisible,
  type ScrollProgress,
} from "./bridge";

const el = <T extends HTMLElement = HTMLElement>(id: string): T => {
  const element = document.getElementById(id);
  if (!element) throw new Error(`missing element #${id}`);
  return element as T;
};

const headingEl = el("previewHeading");
const dimsEl = el("previewDims");
const hideBtn = el<HTMLButtonElement>("previewHide");
const viewportEl = el("previewViewport");
const croppedEl = el("previewCropped");
const emptyEl = el("previewEmpty");
const stageEl = el("previewStage");
const imageA = el<HTMLImageElement>("previewImageA");
const imageB = el<HTMLImageElement>("previewImageB");
const footerEl = el("previewFooter");
const statusEl = el("previewStatus");
const framesEl = el("previewFrames");
const jumpBottomBtn = el<HTMLButtonElement>("previewJumpBottom");

type PreviewStatus = ScrollProgress["status"] | "error";

let sessionId = "";
let sessionSequence = 0;
const seenSessions = new Set<string>();
let latestNativeSession = 0n;

let frames = 0;
let width = 0;
let height = 0;
let status: PreviewStatus = "running";
let cropped = false;
let hiding = false;

let followBottom = true;
let activeImg = imageA;
let stagingImg = imageB;
let loadingUrl = "";
let queuedUrl = "";
let loadedUrl = "";
let loadSeq = 0;
let demoTimer: number | undefined;

// ---------------------------------------------------------------------------
// Rendering
// ---------------------------------------------------------------------------

function statusText(value: PreviewStatus): string {
  if (value === "paused") return "已暂停";
  if (value === "stalled") return "等待继续滚动";
  if (value === "unaligned") return "接不上 · 参照底边往回滚";
  if (value === "max") return "已达上限";
  if (value === "error") return "截图出现异常";
  return "实时拼接中";
}

function renderMeta(): void {
  headingEl.dataset.status = status;
  stageEl.dataset.status = status;
  footerEl.dataset.status = status;
  statusEl.textContent = statusText(status);
  framesEl.textContent = `${frames} 帧`;
  dimsEl.textContent = width > 0 && height > 0 ? `${width} × ${height}` : `${height} px`;
  croppedEl.hidden = !cropped;
  jumpBottomBtn.hidden = followBottom || stageEl.hidden;
}

function scrollToBottom(): void {
  requestAnimationFrame(() => {
    if (!followBottom) return;
    viewportEl.scrollTop = viewportEl.scrollHeight;
  });
}

// ---------------------------------------------------------------------------
// Double-buffered image loader
// ---------------------------------------------------------------------------

function startImageLoad(url: string): void {
  if (!url || url === loadedUrl) return;
  if (loadingUrl) {
    if (url !== loadingUrl) queuedUrl = url;
    return;
  }
  const id = ++loadSeq;
  loadingUrl = url;
  stagingImg.dataset.loadSeq = String(id);
  stagingImg.dataset.sessionSeq = String(sessionSequence);
  stagingImg.src = url;
}

function swapImages(): void {
  activeImg.classList.add("is-staging");
  stagingImg.classList.remove("is-staging");
  const prev = activeImg;
  activeImg = stagingImg;
  stagingImg = prev;
  stageEl.hidden = false;
  emptyEl.hidden = true;
}

function attachImageHandlers(img: HTMLImageElement): void {
  img.addEventListener("load", () => {
    if (
      img !== stagingImg ||
      !loadingUrl ||
      img.dataset.loadSeq !== String(loadSeq) ||
      img.dataset.sessionSeq !== String(sessionSequence)
    ) {
      return;
    }
    swapImages();
    loadedUrl = loadingUrl;
    loadingUrl = "";
    jumpBottomBtn.hidden = followBottom || stageEl.hidden;
    if (followBottom) scrollToBottom();
    if (queuedUrl && queuedUrl !== loadedUrl) {
      const next = queuedUrl;
      queuedUrl = "";
      startImageLoad(next);
    } else {
      queuedUrl = "";
    }
  });

  img.addEventListener("error", () => {
    if (
      img !== stagingImg ||
      !loadingUrl ||
      img.dataset.loadSeq !== String(loadSeq) ||
      img.dataset.sessionSeq !== String(sessionSequence)
    ) {
      return;
    }
    // Keep the previous activeImg intact on transient errors.
    loadingUrl = "";
    if (queuedUrl && queuedUrl !== loadedUrl) {
      const next = queuedUrl;
      queuedUrl = "";
      startImageLoad(next);
    } else {
      queuedUrl = "";
    }
  });
}

attachImageHandlers(imageA);
attachImageHandlers(imageB);

function resetImages(): void {
  ++loadSeq;
  loadingUrl = "";
  queuedUrl = "";
  loadedUrl = "";
  activeImg = imageA;
  stagingImg = imageB;
  imageA.classList.remove("is-staging");
  imageB.classList.add("is-staging");
  imageA.removeAttribute("src");
  imageB.removeAttribute("src");
  imageA.src = "";
  imageB.src = "";
  stageEl.hidden = true;
  emptyEl.hidden = false;
  followBottom = true;
  viewportEl.scrollTop = 0;
  jumpBottomBtn.hidden = true;
}

// ---------------------------------------------------------------------------
// Session lifecycle
// ---------------------------------------------------------------------------

function applyInit(payload: unknown): boolean {
  const init = payload as { sessionId?: unknown } | null;
  if (typeof init?.sessionId !== "string" || !init.sessionId || seenSessions.has(init.sessionId)) {
    return false;
  }
  const nativeSequence = /^scroll-(\d+)$/.exec(init.sessionId);
  if (nativeSequence) {
    const incoming = BigInt(nativeSequence[1]);
    if (incoming <= latestNativeSession) return false;
    latestNativeSession = incoming;
  } else {
    seenSessions.add(init.sessionId);
  }
  sessionId = init.sessionId;
  ++sessionSequence;
  stopDemo();
  frames = 0;
  width = 0;
  height = 0;
  status = "running";
  cropped = false;
  hiding = false;
  hideBtn.disabled = false;
  resetImages();
  renderMeta();
  return true;
}

function applyProgress(payload: ScrollProgress | null | undefined): void {
  if (!payload || !sessionId || payload.sessionId !== sessionId) return;
  frames = Math.max(0, payload.frames || 0);
  if (typeof payload.width === "number" && payload.width > 0) {
    width = Math.round(payload.width);
  }
  height = Math.max(0, payload.height || 0);
  status = (payload.status as PreviewStatus) || "running";
  cropped = Boolean(payload.previewCropped);
  renderMeta();
  if (typeof payload.previewUrl === "string" && payload.previewUrl) {
    startImageLoad(payload.previewUrl);
  }
}

onScrollInit((payload) => {
  if (applyInit(payload) && !hasNative) runDemo();
});

onScrollProgress((payload) => {
  applyProgress(payload);
});

// ---------------------------------------------------------------------------
// Interactions
// ---------------------------------------------------------------------------

viewportEl.addEventListener("scroll", () => {
  const clientH = viewportEl.clientHeight || viewportEl.offsetHeight || 0;
  const gap = viewportEl.scrollHeight - viewportEl.scrollTop - clientH;
  if (gap > 28) {
    if (followBottom) {
      followBottom = false;
      jumpBottomBtn.hidden = stageEl.hidden;
    }
  } else if (gap <= 20) {
    if (!followBottom) {
      followBottom = true;
      jumpBottomBtn.hidden = true;
    }
  }
});

jumpBottomBtn.addEventListener("click", () => {
  followBottom = true;
  jumpBottomBtn.hidden = true;
  viewportEl.scrollTop = viewportEl.scrollHeight;
});

hideBtn.addEventListener("click", async () => {
  if (hiding || !sessionId) return;
  const seq = sessionSequence;
  hiding = true;
  hideBtn.disabled = true;
  try {
    await setScrollPreviewVisible(sessionId, false);
  } catch {
    // Re-enable only if this session is still active.
  } finally {
    if (seq === sessionSequence) {
      hiding = false;
      hideBtn.disabled = false;
    }
  }
});

window.addEventListener("keydown", (event) => {
  if (event.key !== "Escape" || !sessionId) return;
  event.preventDefault();
  void finishScroll(sessionId, "cancel");
});

// ---------------------------------------------------------------------------
// Browser-preview demo
// ---------------------------------------------------------------------------

function demoImageURL(step: number, totalHeight: number): string {
  const blockH = Math.max(180, Math.round(totalHeight / 2));
  const blocks = Array.from({ length: step }, (_, index) => {
    const y = index * 90 + 16;
    const tint = index % 2 === 0 ? "#f3a24e" : "#78a576";
    return `<rect x="14" y="${y}" width="172" height="72" rx="6" fill="#2b2923" stroke="rgba(242,238,228,0.12)"/><rect x="24" y="${y + 14}" width="64" height="8" rx="4" fill="${tint}"/><rect x="24" y="${y + 32}" width="136" height="6" rx="3" fill="#9c9487" opacity="0.65"/><rect x="24" y="${y + 46}" width="104" height="6" rx="3" fill="#9c9487" opacity="0.4"/>`;
  }).join("");
  const svgH = Math.max(blockH, step * 90 + 24);
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="200" height="${svgH}" viewBox="0 0 200 ${svgH}"><rect width="200" height="${svgH}" fill="#1d1c18"/>${blocks}</svg>`;
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`;
}

function stopDemo(): void {
  if (demoTimer !== undefined) {
    window.clearInterval(demoTimer);
    demoTimer = undefined;
  }
}

function runDemo(): void {
  const id = sessionId;
  let step = 0;
  demoTimer = window.setInterval(() => {
    if (id !== sessionId) return;
    step += 1;
    const nextHeight = step * 360;
    applyProgress({
      sessionId: id,
      frames: step,
      width: 1280,
      height: nextHeight,
      status: step >= 6 ? "max" : "running",
      previewUrl: demoImageURL(step, nextHeight),
      previewCropped: false,
    });
    if (step >= 6) stopDemo();
  }, 700);
}

function startDemo(): void {
  if (hasNative) return;
  applyInit({ sessionId: `demo-${sessionSequence + 1}` });
  runDemo();
}

renderMeta();
if (!hasNative) {
  startDemo();
}
