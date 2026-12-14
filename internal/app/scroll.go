package app

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"math"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/echoVic/Pinstill/internal/capture"
	"github.com/echoVic/Pinstill/internal/imagebudget"
	"github.com/echoVic/Pinstill/internal/stitch"
	"github.com/egoist/mygo"
)

const (
	scrollFrameInterval = 340 * time.Millisecond
	scrollAutoInterval  = 420 * time.Millisecond
	scrollInitialDelay  = 260 * time.Millisecond
	scrollMaxFrames     = 120
	scrollMaxHeight     = 30000
	scrollDeltaPixels   = 220
	scrollAutoIdle      = 2500 * time.Millisecond
	scrollGapRetries    = 3
	scrollControlWidth  = 424
	scrollControlHeight = 64
)

// scrollSession is one in-progress scrolling capture.
type scrollSession struct {
	id           string
	mu           sync.Mutex
	rect         Rect
	region       capture.Rect
	auto         bool
	paused       bool
	mode         uint64
	backingScale float64
	acc            *stitch.Accumulator
	preview        *scrollLivePreview
	previewHidden  bool
	previewRev     uint64
	previewWidth   int
	previewURL     string
	previewCropped bool
	frames         int
	height         int
	status         string
	stop           chan struct{}
	done           chan struct{}
	stopped        bool
	cancelled      bool
	finalized      bool
}

func (s *scrollSession) snapshot() (frames, height int, status string, auto bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.frames, s.height, s.status, s.auto
}

func (s *scrollSession) snapshotProgress() (frames, width, height int, status string, auto bool, previewURL string, previewCropped, previewVisible bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.frames, s.previewWidth, s.height, s.status, s.auto, s.previewURL, s.previewCropped, !s.previewHidden
}

func (s *scrollSession) isPreviewHidden() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.previewHidden
}

func (s *scrollSession) setStatus(status string) {
	s.mu.Lock()
	s.status = status
	s.mu.Unlock()
}

func (s *scrollSession) isAuto() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auto
}

func (s *scrollSession) isPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

func (s *scrollSession) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

func (s *scrollSession) isFinalized() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finalized
}

// createScrollControl creates the small window that shows scroll progress and
// actions while the overlay is hidden.
func (a *App) createScrollControl() {
	win := mygo.NewWindow(mygo.WindowOptions{
		Page:              mygo.PageOptions{Session: a.pageSession},
		Title:             "Pinstill 滚动截图",
		Width:             scrollControlWidth,
		Height:            scrollControlHeight,
		Hidden:            true,
		Panel:             true,
		Frameless:         true,
		AlwaysOnTop:       true,
		DisableResize:     true,
		DisableMinimize:   true,
		DisableMaximize:   true,
		DisableFullScreen: true,
		BackgroundColor:   "#141412",
		URL:               "/scroll.html",
	})
	win.OnClose(func(e *mygo.CloseEvent) {
		a.mu.Lock()
		quitting := a.quitting
		a.mu.Unlock()
		if quitting {
			return
		}
		e.PreventDefault()
		go func() {
			if err := a.finishScroll("cancel"); err != nil {
				log.Printf("pinstill: cancel scroll: %v", err)
			}
		}()
	})
	win.SetContentProtection(true)
	win.SetSkipTaskbar(true)
	win.SetVisibleOnAllWorkspaces(true)
	a.control = win
}

// createScrollFrame creates the thin, click-through border that marks the
// scrolling-capture region while the overlay is hidden: the user keeps seeing
// which part of the screen is being captured.
func (a *App) createScrollFrame() {
	win := mygo.NewWindow(mygo.WindowOptions{
		Page:              mygo.PageOptions{Session: a.pageSession},
		Title:             "Pinstill 滚动截图范围",
		Width:             320,
		Height:            240,
		Hidden:            true,
		Frameless:         true,
		Transparent:       true,
		Panel:             true,
		AlwaysOnTop:       true,
		DisableResize:     true,
		DisableMinimize:   true,
		DisableMaximize:   true,
		DisableClose:      true,
		DisableFullScreen: true,
		BackgroundColor:   "rgba(0,0,0,0)",
		URL:               "/frame.html",
	})
	win.SetHasShadow(false)
	win.SetIgnoreMouseEvents(true)
	win.SetContentProtection(true)
	win.SetSkipTaskbar(true)
	win.SetVisibleOnAllWorkspaces(true)
	a.mu.Lock()
	a.scrollFrame = win
	a.mu.Unlock()
}

// scrollFrameBorder is how far outside the capture region the marker is drawn.
// The border has to stay outside the captured pixels: a frame pixel inside the
// region would end up in every stitched screenshot.
const scrollFrameBorder = 2

func scrollFrameBounds(region capture.Rect) mygo.Rectangle {
	return mygo.Rectangle{
		X:      int(math.Round(region.X)) - scrollFrameBorder,
		Y:      int(math.Round(region.Y)) - scrollFrameBorder,
		Width:  int(math.Round(region.Width)) + scrollFrameBorder*2,
		Height: int(math.Round(region.Height)) + scrollFrameBorder*2,
	}
}

// showScrollFrame places the region marker just outside the capture region and
// shows it without stealing focus; the window stays click-through so manual
// scrolling still reaches the app underneath.
func (a *App) showScrollFrame(region capture.Rect) {
	a.mu.Lock()
	win := a.scrollFrame
	a.mu.Unlock()
	if win == nil || win.IsDestroyed() {
		return
	}
	win.SetBounds(scrollFrameBounds(region))
	win.SetHasShadow(false)
	win.SetIgnoreMouseEvents(true)
	win.SetContentProtection(true)
	win.ShowInactive()
}

// hideScrollFrame removes the region marker when the session ends.
func (a *App) hideScrollFrame() {
	a.mu.Lock()
	win := a.scrollFrame
	a.mu.Unlock()
	if win != nil && !win.IsDestroyed() {
		win.Hide()
	}
}

// scrollFrameSize reports the region marker's window size (selftests check that
// it is the capture region plus the 2px border on every side).
func (a *App) scrollFrameSize() (int, int) {
	a.mu.Lock()
	win := a.scrollFrame
	a.mu.Unlock()
	if win == nil || win.IsDestroyed() {
		return 0, 0
	}
	bounds := win.Bounds()
	return bounds.Width, bounds.Height
}

// scrollFrameVisible reports whether the scrolling-capture region marker is on
// screen (used by the selftests).
func (a *App) scrollFrameVisible() bool {
	a.mu.Lock()
	win := a.scrollFrame
	a.mu.Unlock()
	return win != nil && win.IsVisible()
}

// placeScrollControl puts the control bar next to the capture region, without
// covering it.
func (a *App) placeScrollControl(region capture.Rect) mygo.Rectangle {
	a.mu.Lock()
	win := a.control
	a.mu.Unlock()
	if win == nil || win.IsDestroyed() {
		return mygo.Rectangle{}
	}
	width, height := scrollControlWidth, scrollControlHeight
	display := mygo.Screen.DisplayMatching(mygo.Rectangle{
		X: int(region.X), Y: int(region.Y), Width: int(region.Width), Height: int(region.Height),
	})
	area := display.WorkArea
	if area.Width <= 0 {
		area = display.Bounds
	}
	x := int(region.X+region.Width/2) - width/2
	y := int(region.Y+region.Height) + 12
	clamp := func(v, lo, hi int) int {
		if hi < lo {
			return lo
		}
		if v < lo {
			return lo
		}
		if v > hi {
			return hi
		}
		return v
	}
	x = clamp(x, area.X, area.X+area.Width-width)
	y = clamp(y, area.Y, area.Y+area.Height-height)
	// If it would still cover the selection (small screens), move it above.
	if regionIntersects(x, y, width, height, region) {
		y = int(region.Y) - height - 12
		y = clamp(y, area.Y, area.Y+area.Height-height)
	}
	if regionIntersects(x, y, width, height, region) {
		x = area.X + 16
		y = area.Y + 16
	}
	bounds := mygo.Rectangle{X: x, Y: y, Width: width, Height: height}
	win.SetBounds(bounds)
	return bounds
}

func regionIntersects(x, y, w, h int, region capture.Rect) bool {
	return float64(x) < region.X+region.Width && float64(x+w) > region.X &&
		float64(y) < region.Y+region.Height && float64(y+h) > region.Y
}

// startScroll begins a scrolling capture for the current overlay selection.
// It hides the overlay and shows the control bar; the frames are captured
// behind it. The toolbar starts in manual mode. An automatic request falls
// back to manual if the platform or Accessibility permission prevents it.
func (a *App) startScroll(rect Rect, autoScroll bool) error {
	a.scrollMu.Lock()
	defer a.scrollMu.Unlock()
	a.mu.Lock()
	capturing := a.capturing
	overlay := a.overlay
	disp := a.overlayDisplay
	origin := a.overlayRect
	displays := a.captureDisplaysLocked()
	active := a.scroll != nil
	control := a.control
	a.mu.Unlock()
	if active {
		return errors.New("滚动截图已在进行中")
	}
	if !capturing {
		return errors.New("没有进行中的截图")
	}
	autoDenied := autoScroll && (!capture.ScrollSupported() || !capture.AccessibilityGranted())
	effectiveAuto := autoScroll && !autoDenied
	if overlay != nil {
		if live := overlay.ContentBounds(); live.Width > 0 && live.Height > 0 {
			origin = live
		}
	}
	region := capture.Rect{
		X:      float64(origin.X) + rect.X,
		Y:      float64(origin.Y) + rect.Y,
		Width:  rect.Width,
		Height: rect.Height,
	}
	backingScale := disp.ScaleFactor
	if len(displays) > 1 {
		displayIndex := slices.IndexFunc(displays, func(display capture.DisplaySurface) bool {
			return region.Intersect(display.Bounds) == region
		})
		if displayIndex < 0 {
			return errors.New("滚动截图需要在同一台显示器内进行")
		}
		backingScale = displays[displayIndex].Scale
	} else {
		region = clampToDisplay(region, disp.Bounds)
	}
	if region.Empty() || region.Width < 16 || region.Height < 16 {
		return errors.New("滚动截图选区太小")
	}
	if control == nil || control.IsDestroyed() {
		return errors.New("滚动控制窗口不可用")
	}
	if os.Getenv("PINSTILL_SELFTEST_SCROLL_SIM") != "" {
		simulatedScrollCounter.Store(0)
	}
	if overlay != nil {
		overlay.SetOpacity(0)
		overlay.Hide()
	}
	a.mu.Lock()
	a.releaseOverlayCaptureLocked()
	a.scrollSequence++
	id := fmt.Sprintf("scroll-%d", a.scrollSequence)
	a.mu.Unlock()
	session := &scrollSession{
		id:           id,
		rect:         rect,
		region:       region,
		auto:         effectiveAuto,
		backingScale: backingScale,
		acc:          stitch.New(stitch.Options{MaxHeight: scrollMaxHeight}),
		preview:      &scrollLivePreview{},
		status:       "running",
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
	}
	var startErr error
	a.runScrollUI(func() {
		a.mu.Lock()
		if !a.capturing || a.scroll != nil || a.quitting {
			a.mu.Unlock()
			startErr = errors.New("截图请求已取消")
			return
		}
		a.scroll = session
		a.scrollPreviewID = ""
		a.scrollPreviewJPEG = nil
		a.captureGeneration++
		previewWin := a.scrollPreview
		a.mu.Unlock()
		controlBounds := a.placeScrollControl(region)
		a.placeScrollPreview(region, controlBounds)
		control.ShowInactive()
		a.showScrollPreview()
		a.showScrollFrame(region)
		initPayload := ScrollInitPayload{
			SessionID:            session.id,
			Rect:                 rect,
			Auto:                 effectiveAuto,
			AutoDenied:           autoDenied,
			AccessibilityGranted: capture.AccessibilityGranted(),
		}
		emitToWindow(a, control, EventScrollInit, initPayload)
		emitToWindow(a, previewWin, EventScrollInit, initPayload)
	})
	if startErr != nil {
		return startErr
	}
	go a.scrollLoop(session)
	return nil
}

// scrollLoop keeps manual sessions open across pauses. Automatic sessions
// finalize after verified movement followed by a sustained stop.
func (a *App) scrollLoop(session *scrollSession) {
	defer close(session.done)
	if !waitForScrollFrame(session, scrollInitialDelay) {
		return
	}
	var idleSince time.Time
	var gapCount int
	var moved bool
	var mode uint64
	for {
		session.mu.Lock()
		stopped, paused := session.stopped, session.paused
		if mode != session.mode {
			mode = session.mode
			idleSince, gapCount, moved = time.Time{}, 0, false
		}
		session.mu.Unlock()
		if stopped {
			return
		}
		if paused {
			if !waitForScrollFrame(session, 150*time.Millisecond) {
				return
			}
			continue
		}
		frame, err := a.captureScrollFrame(session)
		if err != nil {
			if session.isStopped() {
				return
			}
			a.failScroll(session, "截图失败: "+err.Error())
			return
		}
		img, err := pngToRGBA(frame)
		if err != nil {
			a.failScroll(session, "截图帧解码失败: "+err.Error())
			return
		}
		status := "running"
		static := session.acc.SameAsPrevious(img)
		height, frames := session.acc.Size()
		var (
			hasPreview     bool
			previewWidth   int
			previewURL     string
			previewCropped bool
		)
		if !static {
			_, err = session.acc.Add(img)
			if errors.Is(err, stitch.ErrUnaligned) {
				gapCount++
				status = "unaligned"
			} else if err != nil {
				a.failScroll(session, "拼接失败: "+err.Error())
				return
			} else {
				moved = moved || frames > 0
				height, frames = session.acc.Size()
				gapCount = 0
				if session.preview == nil {
					session.preview = &scrollLivePreview{}
				}
				res := session.acc.Result()
				if res.Image != nil {
					if jpegBytes, cropped, prevErr := session.preview.Update(res.Image, session.acc.LastWriteAt()); prevErr == nil && len(jpegBytes) > 0 && session.id != "" {
						previewID := "live-" + session.id + ".jpg"
						a.mu.Lock()
						if a.scroll == session && !a.quitting {
							a.scrollPreviewID = previewID
							a.scrollPreviewJPEG = jpegBytes
						}
						a.mu.Unlock()
						session.previewRev++
						hasPreview = true
						previewWidth = res.Image.Bounds().Dx()
						previewCropped = cropped
						previewURL = a.shotURL(fmt.Sprintf("/s/%s?v=%d", previewID, session.previewRev))
					}
				}
			}
			idleSince = time.Time{}
		} else {
			gapCount = 0
			if idleSince.IsZero() {
				idleSince = time.Now()
			}
		}

		session.mu.Lock()
		current := !session.stopped && !session.paused && session.mode == mode
		idle := !idleSince.IsZero()
		wasAuto := session.auto
		autoIdle := current && session.auto && idle && time.Since(idleSince) >= scrollAutoIdle
		if current && session.auto && (gapCount >= scrollGapRetries || autoIdle && !moved) {
			session.auto = false
		}
		if idle && !session.auto && (frames > 1 || session.status == "stalled" || wasAuto) {
			status = "stalled"
		}
		if !current {
			status = session.status
		}
		changed := session.frames != frames || session.height != height || session.status != status || session.auto != wasAuto || hasPreview
		session.frames, session.height, session.status = frames, height, status
		if hasPreview {
			session.previewWidth = previewWidth
			session.previewURL = previewURL
			session.previewCropped = previewCropped
		}
		auto := session.auto
		session.mu.Unlock()
		if changed {
			a.emitScrollProgress(session)
		}
		if autoIdle && moved && a.finalizeScroll(session, "stalled", mode) {
			return
		}
		if current && scrollReachedLimit(session) && a.finalizeScroll(session, "max", mode) {
			return
		}
		interval := scrollFrameInterval
		if current && auto && gapCount == 0 {
			if err := session.advanceScroll(mode); err != nil {
				a.failScroll(session, "滚动失败: "+err.Error())
				return
			}
			interval = scrollAutoInterval
		}
		if !waitForScrollFrame(session, interval) {
			return
		}
	}
}

func waitForScrollFrame(session *scrollSession, delay time.Duration) bool {
	select {
	case <-session.stop:
		return false
	case <-time.After(delay):
		return true
	}
}

func (session *scrollSession) advanceScroll(mode uint64) error {
	if !capture.ScrollSupported() || os.Getenv("PINSTILL_SELFTEST_SCROLL_SIM") != "" {
		return nil
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.auto || session.paused || session.stopped || session.mode != mode {
		return nil
	}
	region := session.region
	center := capture.Point{X: region.X + region.Width/2, Y: region.Y + region.Height/2}
	step := min(scrollDeltaPixels, max(1, int(region.Height)/3))
	return capture.ScrollWheel(center, -int32(step))
}

func scrollReachedLimit(session *scrollSession) bool {
	return session.frames >= scrollMaxFrames || session.height >= scrollMaxHeight || session.acc.Result().ReachedMax
}

// failScroll reports a scroll session that could not continue.
func (a *App) failScroll(session *scrollSession, message string) {
	session.setStatus("error")
	a.emitScrollProgress(session)
	time.Sleep(700 * time.Millisecond)
	a.runScrollUI(func() {
		if !a.scrollResultIsCurrent(session) {
			return
		}
		a.toast(message, "error")
		a.clearScrollSessionOnUI(session)
	})
}

// finalizeScroll stitches, stores and previews a finished scrolling capture.
// It runs at the end of the capture loop (never for a cancel); the session is
// cleared once the preview window is up.
func (a *App) finalizeScroll(session *scrollSession, status string, mode uint64) bool {
	a.mu.Lock()
	active := a.scroll == session
	a.mu.Unlock()
	if !active {
		return false
	}
	session.mu.Lock()
	// A manual finish first stops and joins the capture loop. That stop is
	// not a cancellation; automatic finalization must still respect it.
	staleAutoEnd := status == "stalled" && (!session.auto || session.paused || session.mode != mode)
	if session.finalized || (session.stopped && status != "finish") || staleAutoEnd {
		session.mu.Unlock()
		return false
	}
	session.finalized = true
	frames := session.frames
	session.mu.Unlock()
	a.runScrollUI(func() {
		if !a.scrollResultIsCurrent(session) {
			return
		}
		a.mu.Lock()
		control := a.control
		a.mu.Unlock()
		if control != nil && !control.IsDestroyed() {
			control.Hide()
		}
		a.hideScrollPreview()
	})
	res := session.acc.Result()
	if res.Image == nil || res.Image.Bounds().Dy() < 2 {
		a.toast("滚动截图没有抓到有效画面", "error")
		a.clearScrollSession(session)
		return true
	}
	encoded, err := imagebudget.EncodePNG(res.Image)
	if err != nil {
		a.toast("长图编码失败: "+err.Error(), "error")
		a.clearScrollSession(session)
		return true
	}
	capped := status == "max"
	if err := a.showScrollResultFor(session, encoded, frames, capped); err != nil && a.scrollResultIsCurrent(session) {
		a.toast("滚动截图保存失败: "+err.Error(), "error")
	}
	a.clearScrollSession(session)
	return true
}

// clearScrollSession releases the session and the capture state.
func (a *App) clearScrollSession(session *scrollSession) {
	a.runScrollUI(func() { a.clearScrollSessionOnUI(session) })
}

// UI-thread serialization keeps an old hide from crossing a new session's show.
func (a *App) clearScrollSessionOnUI(session *scrollSession) {
	a.mu.Lock()
	active := a.scroll == session
	control := a.control
	a.mu.Unlock()
	if !active {
		return
	}
	if control != nil && !control.IsDestroyed() {
		control.Hide()
	}
	a.hideScrollPreview()
	a.hideScrollFrame()
	a.mu.Lock()
	if a.scroll == session {
		a.scroll = nil
		a.scrollPreviewID = ""
		a.scrollPreviewJPEG = nil
		a.capturing = false
		a.restoreMainAfterCapture = false
	}
	a.mu.Unlock()
}

// emitScrollProgress sends the session state to the control and preview windows.
func (a *App) emitScrollProgress(session *scrollSession) {
	a.mu.Lock()
	control := a.control
	preview := a.scrollPreview
	a.mu.Unlock()
	frames, width, height, status, auto, previewURL, previewCropped, previewVisible := session.snapshotProgress()
	payload := ScrollProgressPayload{
		SessionID:      session.id,
		Frames:         frames,
		Height:         height,
		Status:         status,
		Auto:           auto,
		Width:          width,
		PreviewURL:     previewURL,
		PreviewCropped: previewCropped,
		PreviewVisible: &previewVisible,
	}
	emitToWindow(a, control, EventScrollProgress, payload)
	emitToWindow(a, preview, EventScrollProgress, payload)
}

// setScrollAuto switches the running session between auto and manual scrolling.
func (a *App) setScrollAuto(enabled bool) error {
	a.mu.Lock()
	session := a.scroll
	a.mu.Unlock()
	if session == nil {
		return errors.New("没有进行中的滚动截图")
	}
	if enabled && !capture.AccessibilityGranted() {
		return errors.New("自动滚动需要「辅助功能」权限：请到系统设置 → 隐私与安全性 → 辅助功能中允许 Pinstill")
	}
	if enabled && !capture.ScrollSupported() {
		return errors.New("当前平台暂不支持自动滚动")
	}
	session.mu.Lock()
	if session.auto != enabled {
		session.auto = enabled
		session.mode++
		if !session.paused {
			session.status = "running"
		}
	}
	session.mu.Unlock()
	a.emitScrollProgress(session)
	return nil
}

// setScrollPaused pauses or resumes frame capturing for the running session.
func (a *App) setScrollPaused(paused bool) error {
	a.mu.Lock()
	session := a.scroll
	a.mu.Unlock()
	if session == nil {
		return errors.New("没有进行中的滚动截图")
	}
	session.mu.Lock()
	if session.paused != paused {
		session.mode++
	}
	session.paused = paused
	if paused {
		session.status = "paused"
	} else {
		session.status = "running"
	}
	session.mu.Unlock()
	a.emitScrollProgress(session)
	return nil
}

// finishScroll ends the session: "finish" stitches and previews immediately,
// "cancel" discards it.
func (a *App) finishScroll(action string) error {
	return a.finishScrollIdentity("", action)
}

func (a *App) finishScrollIdentity(id, action string) error {
	a.scrollMu.Lock()
	defer a.scrollMu.Unlock()
	a.mu.Lock()
	session := a.scroll
	a.mu.Unlock()
	if session == nil {
		return errors.New("没有进行中的滚动截图")
	}
	if id != "" && session.id != id {
		return errors.New("滚动截图会话已结束")
	}
	if action != "finish" && action != "cancel" {
		return fmt.Errorf("未知的滚动截图动作 %q", action)
	}
	// Cancellation and result publication share the UI queue, so cancellation
	// cannot slip between the final identity check and opening the preview.
	a.runScrollUI(func() {
		session.mu.Lock()
		if action == "cancel" {
			session.cancelled = true
		}
		if !session.stopped {
			session.stopped = true
			close(session.stop)
		}
		session.mu.Unlock()
	})
	select {
	case <-session.done:
	case <-time.After(10 * time.Second):
		return errors.New("滚动截图仍在停止中，请稍后重试")
	}
	if action == "cancel" {
		a.clearScrollSession(session)
		return nil
	}
	if session.isFinalized() {
		// The loop reached the end of the page and already opened the preview.
		return nil
	}
	a.finalizeScroll(session, "finish", 0)
	return nil
}

// applyCaptureAction performs one of the capture actions on finished pixels.
func (a *App) applyCaptureAction(action string, pngBytes []byte, payload capturePayload) (CaptureActionResult, error) {
	switch action {
	case "copy":
		if err := mygo.Clipboard.WriteImage(pngBytes); err != nil {
			return CaptureActionResult{}, fmt.Errorf("写入剪贴板失败: %w", err)
		} else {
			a.toast("截图已复制到剪贴板", "success")
		}
	case "pin":
		if _, err := a.pinPNG(pngBytes, payload.Width, payload.Height); err != nil {
			return CaptureActionResult{}, fmt.Errorf("固定到屏幕失败: %w", err)
		} else {
			a.toast("已固定到屏幕", "success")
		}
	case "hang":
		if err := a.hangPNG(pngBytes); err != nil {
			return CaptureActionResult{}, fmt.Errorf("挂到晾绳失败: %w", err)
		}
		a.toast("已挂到桌面晾绳", "success")
	case "save":
		if path, err := a.savePNGBytes(pngBytes); err != nil {
			return CaptureActionResult{}, fmt.Errorf("保存失败: %w", err)
		} else if path != "" {
			a.toast("已保存到 "+path, "success")
		} else {
			return CaptureActionResult{Cancelled: true}, nil
		}
	default:
		return CaptureActionResult{}, fmt.Errorf("未知的截图动作 %q", action)
	}
	a.playSoundIfEnabled(a.settingsSnapshot())
	return CaptureActionResult{Completed: true}, nil
}

// pngToRGBA decodes a PNG frame into an RGBA image.
func pngToRGBA(data []byte) (*image.RGBA, error) {
	img, err := imagebudget.DecodePNG(data)
	if err != nil {
		return nil, err
	}
	if rgba, ok := img.(*image.RGBA); ok {
		return rgba, nil
	}
	out := image.NewRGBA(img.Bounds())
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	return out, nil
}

// simulatedScrollFrame produces synthetic frames for the scroll selftest.
var (
	simulatedScrollCounter atomic.Int64
	simulatedTallOnce      sync.Once
	simulatedTall          *image.RGBA
)

// simulatedTallImage draws the tall page the scroll selftest scrolls over.
func simulatedTallImage() *image.RGBA {
	simulatedTallOnce.Do(func() {
		const width, height = 1280, 2600
		img := image.NewRGBA(image.Rect(0, 0, width, height))
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				h := uint32(y)*2654435761 ^ uint32(x)*2246822519
				img.SetRGBA(x, y, color.RGBA{
					R: uint8(h >> 24),
					G: uint8(h >> 16),
					B: uint8(h >> 8),
					A: 255,
				})
			}
		}
		simulatedTall = img
	})
	return simulatedTall
}

// simulatedScrollFrame returns the next frame of the simulated page.
func simulatedScrollFrame() []byte {
	tall := simulatedTallImage()
	idx := int(simulatedScrollCounter.Add(1) - 1)
	maxIdx := (tall.Bounds().Dy() - 800) / 300
	if idx > maxIdx {
		idx = maxIdx
	}
	top := idx * 300
	frame := image.NewRGBA(image.Rect(0, 0, 1280, 800))
	draw.Draw(frame, frame.Bounds(), tall, image.Pt(0, top), draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, frame); err != nil {
		return nil
	}
	return buf.Bytes()
}
