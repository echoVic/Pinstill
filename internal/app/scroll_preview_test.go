package app

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/echoVic/Pinstill/internal/capture"
	"github.com/echoVic/Pinstill/internal/stitch"
	"github.com/egoist/mygo"
)

func TestScrollPreviewBoundsPlacement(t *testing.T) {
	area := mygo.Rectangle{X: 0, Y: 25, Width: 1440, Height: 875}

	t.Run("prefers right of region", func(t *testing.T) {
		region := capture.Rect{X: 200, Y: 120, Width: 500, Height: 400}
		control := mygo.Rectangle{X: 238, Y: 532, Width: scrollControlWidth, Height: scrollControlHeight}
		got := scrollPreviewBounds(region, area, control)
		if got.X != 712 || got.Y != 120 || got.Width != scrollPreviewWidth || got.Height != 400 {
			t.Fatalf("right placement = %+v", got)
		}
		if regionIntersects(got.X, got.Y, got.Width, got.Height, region) || rectsOverlap(got, control) {
			t.Fatalf("right placement overlapped region or control: %+v", got)
		}
	})

	t.Run("falls back to left when right has no room", func(t *testing.T) {
		region := capture.Rect{X: 800, Y: 140, Width: 600, Height: 380}
		control := mygo.Rectangle{X: 888, Y: 532, Width: scrollControlWidth, Height: scrollControlHeight}
		got := scrollPreviewBounds(region, area, control)
		wantX := 800 - scrollPreviewWidth - scrollPreviewGap
		if got.X != wantX || got.Y != 140 || got.Width != scrollPreviewWidth || got.Height != 380 {
			t.Fatalf("left placement = %+v, want X=%d", got, wantX)
		}
		if regionIntersects(got.X, got.Y, got.Width, got.Height, region) || rectsOverlap(got, control) {
			t.Fatalf("left placement overlapped region or control: %+v", got)
		}
	})

	t.Run("falls back to bottom-left on full-screen selection", func(t *testing.T) {
		region := capture.Rect{X: 0, Y: 25, Width: 1440, Height: 875}
		control := mygo.Rectangle{X: 16, Y: 41, Width: scrollControlWidth, Height: scrollControlHeight}
		got := scrollPreviewBounds(region, area, control)
		if got.X != 16 || got.Y != area.Y+area.Height-scrollPreviewMaxHeight-16 {
			t.Fatalf("bottom-left fallback = %+v", got)
		}
		if rectsOverlap(got, control) {
			t.Fatalf("bottom-left fallback overlapped control: %+v", got)
		}
	})

	t.Run("nudges vertically around control bar on the side", func(t *testing.T) {
		region := capture.Rect{X: 100, Y: 400, Width: 600, Height: 300}
		// Control sits right in the middle-right where preview wants to appear.
		control := mygo.Rectangle{X: 700, Y: 420, Width: scrollControlWidth, Height: scrollControlHeight}
		got := scrollPreviewBounds(region, area, control)
		if rectsOverlap(got, control) {
			t.Fatalf("preview overlapped control bar: got=%+v control=%+v", got, control)
		}
		if got.X != 712 {
			t.Fatalf("expected nudged right placement, got %+v", got)
		}
	})

	t.Run("handles negative multi-monitor origin", func(t *testing.T) {
		negArea := mygo.Rectangle{X: -1920, Y: 0, Width: 1920, Height: 1080}
		region := capture.Rect{X: -1700, Y: 100, Width: 500, Height: 320}
		got := scrollPreviewBounds(region, negArea, mygo.Rectangle{})
		if got.X != -1188 || got.Y != 100 || got.Width != scrollPreviewWidth || got.Height != 320 {
			t.Fatalf("negative origin placement = %+v", got)
		}
	})

	t.Run("clamps height on short screen when control overlaps bottom-left", func(t *testing.T) {
		shortArea := mygo.Rectangle{X: 0, Y: 0, Width: 800, Height: 340}
		region := capture.Rect{X: 0, Y: 0, Width: 800, Height: 340}
		control := mygo.Rectangle{X: 16, Y: 16, Width: scrollControlWidth, Height: scrollControlHeight}
		got := scrollPreviewBounds(region, shortArea, control)
		if got.X != 16 || got.Y < control.Y+control.Height+scrollPreviewGap {
			t.Fatalf("short screen placement = %+v", got)
		}
		if got.Y+got.Height > shortArea.Y+shortArea.Height {
			t.Fatalf("short screen placement escaped bottom: %+v", got)
		}
		if rectsOverlap(got, control) {
			t.Fatalf("short screen placement overlapped control: %+v", got)
		}
	})
}

func makePatternRGBA(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*3 + y*5) % 256),
				G: uint8((x*7 + y*11) % 256),
				B: uint8((x*13 + y*17) % 256),
				A: 255,
			})
		}
	}
	return img
}

func TestScrollLivePreviewUpdate(t *testing.T) {
	t.Run("rejects nil or empty image", func(t *testing.T) {
		var p scrollLivePreview
		if _, _, err := p.Update(nil, 0); err == nil {
			t.Fatal("expected error for nil image")
		}
		if _, _, err := p.Update(image.NewRGBA(image.Rect(0, 0, 0, 0)), 0); err == nil {
			t.Fatal("expected error for empty image")
		}
	})

	t.Run("downscales and incrementally appends accurately", func(t *testing.T) {
		var inc scrollLivePreview
		tall := makePatternRGBA(720, 1200)

		first := tall.SubImage(image.Rect(0, 0, 720, 500)).(*image.RGBA)
		jpg1, cropped1, err := inc.Update(first, 0)
		if err != nil {
			t.Fatalf("first Update() error = %v", err)
		}
		if cropped1 || !gnHasJPEGMagic(jpg1) {
			t.Fatalf("first Update() cropped=%v magic=%v", cropped1, gnHasJPEGMagic(jpg1))
		}
		w1, h1 := gnImageConfig(t, jpg1)
		if w1 != scrollPreviewImageMaxWidth || h1 != 250 {
			t.Fatalf("first preview dims = %dx%d, want %dx250", w1, h1, scrollPreviewImageMaxWidth)
		}

		// Incremental append starting at row 500.
		jpg2, cropped2, err := inc.Update(tall, 500)
		if err != nil {
			t.Fatalf("second Update() error = %v", err)
		}
		if cropped2 {
			t.Fatal("unexpected crop at 1200px height")
		}
		w2, h2 := gnImageConfig(t, jpg2)
		if w2 != scrollPreviewImageMaxWidth || h2 != 600 {
			t.Fatalf("second preview dims = %dx%d, want %dx600", w2, h2, scrollPreviewImageMaxWidth)
		}

		// Compare against a fresh full-image downscale.
		var full scrollLivePreview
		fullJPG, _, err := full.Update(tall, 0)
		if err != nil {
			t.Fatalf("full Update() error = %v", err)
		}
		incImg, err := jpeg.Decode(bytes.NewReader(jpg2))
		if err != nil {
			t.Fatalf("decode incremental jpeg: %v", err)
		}
		fullImg, err := jpeg.Decode(bytes.NewReader(fullJPG))
		if err != nil {
			t.Fatalf("decode full jpeg: %v", err)
		}
		if incImg.Bounds().Size() != fullImg.Bounds().Size() {
			t.Fatalf("size mismatch: inc=%v full=%v", incImg.Bounds(), fullImg.Bounds())
		}
		absDiff := func(a, b int) int {
			if a < b {
				return b - a
			}
			return a - b
		}
		var diffSum, samples int64
		for y := 0; y < incImg.Bounds().Dy(); y++ {
			for x := 0; x < incImg.Bounds().Dx(); x++ {
				r1, g1, b1, _ := incImg.At(x, y).RGBA()
				r2, g2, b2, _ := fullImg.At(x, y).RGBA()
				diffSum += int64(absDiff(int(r1>>8), int(r2>>8)) + absDiff(int(g1>>8), int(g2>>8)) + absDiff(int(b1>>8), int(b2>>8)))
				samples += 3
			}
		}
		meanDiff := float64(diffSum) / float64(samples)
		if meanDiff > 2.5 {
			t.Fatalf("incremental preview diverged from full scale: meanDiff=%.2f", meanDiff)
		}
	})

	t.Run("footer rewrite updates bottom rows", func(t *testing.T) {
		var p scrollLivePreview
		img := makePatternRGBA(360, 600)
		if _, _, err := p.Update(img, 0); err != nil {
			t.Fatal(err)
		}
		// Overwrite bottom 60 rows with bright amber.
		for y := 540; y < 600; y++ {
			for x := 0; x < 360; x++ {
				img.SetRGBA(x, y, color.RGBA{R: 243, G: 162, B: 78, A: 255})
			}
		}
		jpg, _, err := p.Update(img, 540)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := jpeg.Decode(bytes.NewReader(jpg))
		if err != nil {
			t.Fatal(err)
		}
		r, g, b, _ := decoded.At(180, 570).RGBA()
		if r>>8 < 220 || g>>8 < 140 || b>>8 > 100 {
			t.Fatalf("bottom row not updated to amber: rgb=(%d,%d,%d)", r>>8, g>>8, b>>8)
		}
	})

	t.Run("crops top when scaled height exceeds 4800px", func(t *testing.T) {
		var p scrollLivePreview
		// 360px wide keeps 1:1 scale so 5200px height triggers cropping to 4800px.
		tall := image.NewRGBA(image.Rect(0, 0, 360, 5200))
		for y := 400; y < 5200; y++ {
			c := color.RGBA{R: 40, G: 180, B: 90, A: 255}
			for x := 0; x < 360; x++ {
				tall.SetRGBA(x, y, c)
			}
		}
		jpg, cropped, err := p.Update(tall, 0)
		if err != nil {
			t.Fatalf("Update(tall) error = %v", err)
		}
		if !cropped {
			t.Fatal("expected cropped=true for 5200px height")
		}
		w, h := gnImageConfig(t, jpg)
		if w != 360 || h != scrollPreviewImageMaxHeight {
			t.Fatalf("cropped dims = %dx%d, want 360x%d", w, h, scrollPreviewImageMaxHeight)
		}
	})
}

func TestServeSessionPreviewServesLiveJPEGAndCleansUp(t *testing.T) {
	jpegBytes := gnJPEGData(t, 120, 240, 75)
	a := &App{
		scrollPreviewID:   "live-scroll-7.jpg",
		scrollPreviewJPEG: jpegBytes,
	}

	req := httptest.NewRequest(http.MethodGet, "http://shot.localhost/s/live-scroll-7.jpg?v=3", nil)
	rec := httptest.NewRecorder()
	a.serveSessionPreview(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("Content-Type = %q, want image/jpeg", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if !bytes.Equal(rec.Body.Bytes(), jpegBytes) {
		t.Fatal("served bytes mismatch")
	}

	// Quitting hides previews.
	a.quitting = true
	recQuit := httptest.NewRecorder()
	a.serveSessionPreview(recQuit, req)
	if recQuit.Code != http.StatusNotFound {
		t.Fatalf("quitting status = %d, want 404", recQuit.Code)
	}

	// Clearing scroll session clears preview data.
	a.quitting = false
	sess := &scrollSession{id: "scroll-7"}
	a.scroll = sess
	a.clearScrollSessionOnUI(sess)
	recCleared := httptest.NewRecorder()
	a.serveSessionPreview(recCleared, req)
	if recCleared.Code != http.StatusNotFound {
		t.Fatalf("cleared status = %d, want 404", recCleared.Code)
	}
}

func TestCaptureScrollFrameWithChromeHandlesPreviewVisibility(t *testing.T) {
	t.Setenv("PINSTILL_SELFTEST_FAKE_CAPTURE", "1")
	region := capture.Rect{X: 0, Y: 0, Width: 1000, Height: 700}

	t.Run("non-overlapping control and preview never flicker", func(t *testing.T) {
		sess := &scrollSession{
			id:     "scroll-1",
			region: capture.Rect{X: 100, Y: 100, Width: 400, Height: 300},
			stop:   make(chan struct{}),
			done:   make(chan struct{}),
		}
		control := &fakeScrollChrome{visible: true, bounds: mygo.Rectangle{X: 100, Y: 412, Width: 424, Height: 64}}
		preview := &fakeScrollChrome{visible: true, bounds: mygo.Rectangle{X: 512, Y: 100, Width: 220, Height: 300}}
		a := &App{scroll: sess, capturing: true}
		if _, err := a.captureScrollFrameWithChrome(sess, control, preview, 0); err != nil {
			t.Fatal(err)
		}
		if control.hides != 0 || preview.hides != 0 || !preview.visible {
			t.Fatalf("non-overlapping chrome flickered: control=%+v preview=%+v", control, preview)
		}
	})

	t.Run("overlapping preview is hidden and restored when visible", func(t *testing.T) {
		sess := &scrollSession{id: "scroll-1", region: region, stop: make(chan struct{}), done: make(chan struct{})}
		control := &fakeScrollChrome{visible: true, bounds: mygo.Rectangle{X: 1100, Y: 100, Width: 424, Height: 64}}
		preview := &fakeScrollChrome{visible: true, bounds: mygo.Rectangle{X: 16, Y: 200, Width: 220, Height: 300}}
		a := &App{scroll: sess, capturing: true}
		if _, err := a.captureScrollFrameWithChrome(sess, control, preview, 0); err != nil {
			t.Fatal(err)
		}
		if control.hides != 0 || preview.hides != 1 || preview.showInactive != 1 || !preview.visible {
			t.Fatalf("unexpected restore: control=%+v preview=%+v", control, preview)
		}
	})

	t.Run("user-hidden preview is never shown back after capture", func(t *testing.T) {
		sess := &scrollSession{
			id:            "scroll-1",
			region:        region,
			previewHidden: true,
			stop:          make(chan struct{}),
			done:          make(chan struct{}),
		}
		control := &fakeScrollChrome{visible: true, bounds: mygo.Rectangle{X: 16, Y: 16, Width: 424, Height: 64}}
		// Even if visible was still true mid-transition, previewHidden prevents restore.
		preview := &fakeScrollChrome{visible: true, bounds: mygo.Rectangle{X: 16, Y: 200, Width: 220, Height: 300}}
		a := &App{scroll: sess, capturing: true}
		if _, err := a.captureScrollFrameWithChrome(sess, control, preview, 0); err != nil {
			t.Fatal(err)
		}
		if preview.hides != 1 || preview.showInactive != 0 || preview.visible {
			t.Fatalf("user-hidden preview was restored: %+v", preview)
		}
	})
}

func TestSetScrollPreviewVisibleFor(t *testing.T) {
	sess := &scrollSession{id: "scroll-9", stop: make(chan struct{}), done: make(chan struct{})}
	a := &App{scroll: sess, capturing: true}

	if err := a.setScrollPreviewVisibleFor("other", false); err == nil {
		t.Fatal("expected error for wrong session ID")
	}
	if err := a.setScrollPreviewVisibleFor("scroll-9", false); err != nil {
		t.Fatalf("hide error = %v", err)
	}
	if !sess.isPreviewHidden() {
		t.Fatal("expected previewHidden=true after hiding")
	}
	if err := a.setScrollPreviewVisibleFor("scroll-9", true); err != nil {
		t.Fatalf("show error = %v", err)
	}
	if sess.isPreviewHidden() {
		t.Fatal("expected previewHidden=false after showing")
	}
}

func TestScrollLoopProducesLivePreviewAndFinishClearsIt(t *testing.T) {
	t.Setenv("PINSTILL_SELFTEST_SCROLL_SIM", "1")
	simulatedScrollCounter.Store(0)
	synctest.Test(t, func(t *testing.T) {
		sess := &scrollSession{
			id:      "scroll-42",
			region:  capture.Rect{Width: 520, Height: 420},
			acc:     stitch.New(stitch.Options{}),
			preview: &scrollLivePreview{},
			stop:    make(chan struct{}),
			done:    make(chan struct{}),
		}
		a := &App{
			shotBase:  "shot://localhost",
			scroll:    sess,
			capturing: true,
			settings:  Settings{KeepHistory: true},
		}
		go a.scrollLoop(sess)
		defer func() {
			sess.mu.Lock()
			if !sess.stopped {
				sess.stopped = true
				close(sess.stop)
			}
			sess.mu.Unlock()
			<-sess.done
		}()

		time.Sleep(6 * time.Second)
		synctest.Wait()

		a.mu.Lock()
		previewID := a.scrollPreviewID
		previewJPEG := append([]byte(nil), a.scrollPreviewJPEG...)
		a.mu.Unlock()

		if previewID != "live-scroll-42.jpg" {
			t.Fatalf("scrollPreviewID = %q, want live-scroll-42.jpg", previewID)
		}
		if !gnHasJPEGMagic(previewJPEG) {
			t.Fatalf("scrollPreviewJPEG missing JPEG header (%d bytes)", len(previewJPEG))
		}
		_, w, _, _, _, url, cropped, visible := sess.snapshotProgress()
		if w != 1280 || url == "" || cropped || !visible {
			t.Fatalf("unexpected snapshotProgress: w=%d url=%q cropped=%v visible=%v", w, url, cropped, visible)
		}

		if err := a.finishScrollIdentity("scroll-42", "cancel"); err != nil {
			t.Fatalf("finishScrollIdentity(cancel) error = %v", err)
		}
		a.mu.Lock()
		clearedID := a.scrollPreviewID
		clearedLen := len(a.scrollPreviewJPEG)
		a.mu.Unlock()
		if clearedID != "" || clearedLen != 0 {
			t.Fatalf("preview state not cleared on finish: id=%q len=%d", clearedID, clearedLen)
		}
	})
}
