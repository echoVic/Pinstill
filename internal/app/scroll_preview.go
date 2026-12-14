package app

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	"log"
	"math"

	"github.com/echoVic/Pinstill/internal/capture"
	"github.com/egoist/mygo"
	xdraw "golang.org/x/image/draw"
)

const (
	scrollPreviewWidth          = 220
	scrollPreviewMinHeight      = 260
	scrollPreviewMaxHeight      = 520
	scrollPreviewGap            = 12
	scrollPreviewImageMaxWidth  = 360
	scrollPreviewImageMaxHeight = 4800
	scrollPreviewJPEGQuality    = 75
)

func clampInt(v, lo, hi int) int {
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

func rectsOverlap(a, b mygo.Rectangle) bool {
	if a.Width <= 0 || a.Height <= 0 || b.Width <= 0 || b.Height <= 0 {
		return false
	}
	return a.X < b.X+b.Width && a.X+a.Width > b.X &&
		a.Y < b.Y+b.Height && a.Y+a.Height > b.Y
}

// scrollPreviewBounds places the live scrolling-capture preview beside the
// capture region (right -> left -> bottom-left fallback) while avoiding the
// control bar.
func scrollPreviewBounds(region capture.Rect, area mygo.Rectangle, controlBounds mygo.Rectangle) mygo.Rectangle {
	w := min(scrollPreviewWidth, max(140, area.Width-32))
	if area.Width > 0 && w > area.Width {
		w = area.Width
	}
	maxH := min(scrollPreviewMaxHeight, max(scrollPreviewMinHeight, area.Height-32))
	h := clampInt(int(math.Round(region.Height)), scrollPreviewMinHeight, maxH)
	h = min(h, max(160, area.Height-32))
	if area.Height > 0 && h > area.Height {
		h = area.Height
	}

	trySide := func(x int) (mygo.Rectangle, bool, bool) {
		y := clampInt(int(math.Round(region.Y)), area.Y, area.Y+area.Height-h)
		if x < area.X || x+w > area.X+area.Width || regionIntersects(x, y, w, h, region) {
			return mygo.Rectangle{}, false, false
		}
		cand := mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
		if !rectsOverlap(cand, controlBounds) {
			return cand, true, true
		}
		candidates := []int{
			controlBounds.Y - h - scrollPreviewGap,
			controlBounds.Y + controlBounds.Height + scrollPreviewGap,
		}
		for _, ny := range candidates {
			if ny < area.Y || ny+h > area.Y+area.Height {
				continue
			}
			nudged := mygo.Rectangle{X: x, Y: ny, Width: w, Height: h}
			if !regionIntersects(nudged.X, nudged.Y, nudged.Width, nudged.Height, region) && !rectsOverlap(nudged, controlBounds) {
				return nudged, true, true
			}
		}
		return cand, true, false
	}

	rightX := int(math.Round(region.X+region.Width)) + scrollPreviewGap
	leftX := int(math.Round(region.X)) - w - scrollPreviewGap

	rightRect, rightFits, rightClear := trySide(rightX)
	if rightFits && rightClear {
		return rightRect
	}
	leftRect, leftFits, leftClear := trySide(leftX)
	if leftFits && leftClear {
		return leftRect
	}
	if rightFits {
		return rightRect
	}
	if leftFits {
		return leftRect
	}

	// Fallback: bottom-left corner inside the work area.
	x := clampInt(area.X+16, area.X, area.X+area.Width-w)
	y := clampInt(area.Y+area.Height-h-16, area.Y, area.Y+area.Height-h)
	cand := mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
	if !rectsOverlap(cand, controlBounds) {
		return cand
	}

	controlMidY := controlBounds.Y + controlBounds.Height/2
	areaMidY := area.Y + area.Height/2
	if controlMidY < areaMidY {
		belowTop := controlBounds.Y + controlBounds.Height + scrollPreviewGap
		avail := area.Y + area.Height - belowTop - 16
		if avail < 160 {
			avail = area.Y + area.Height - belowTop
		}
		if avail > 0 {
			nh := min(h, max(min(160, avail), avail))
			if nh > avail {
				nh = avail
			}
			ny := clampInt(area.Y+area.Height-nh-16, belowTop, area.Y+area.Height-nh)
			return mygo.Rectangle{X: x, Y: ny, Width: w, Height: nh}
		}
	} else {
		avail := controlBounds.Y - scrollPreviewGap - (area.Y + 16)
		if avail < 160 {
			avail = controlBounds.Y - scrollPreviewGap - area.Y
		}
		if avail > 0 {
			nh := min(h, max(min(160, avail), avail))
			if nh > avail {
				nh = avail
			}
			ny := clampInt(controlBounds.Y-nh-scrollPreviewGap, area.Y, area.Y+area.Height-nh)
			return mygo.Rectangle{X: x, Y: ny, Width: w, Height: nh}
		}
	}

	return cand
}

// scrollLivePreview incrementally downscales the stitched canvas and encodes a
// JPEG tail view for the floating preview window. Owned by the scrollLoop
// goroutine and kept synchronous for deterministic tests.
type scrollLivePreview struct {
	canvas       *image.RGBA
	scaledHeight int
}

// Update refreshes the downscaled preview buffer from src starting at
// dirtySrcTop and returns JPEG bytes plus whether the top was cropped.
func (p *scrollLivePreview) Update(src *image.RGBA, dirtySrcTop int) ([]byte, bool, error) {
	if src == nil || src.Bounds().Empty() {
		return nil, false, errors.New("scroll preview: empty image")
	}
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	dstW := min(srcW, scrollPreviewImageMaxWidth)
	scale := float64(dstW) / float64(srcW)
	dstH := max(1, int(math.Round(float64(srcH)*scale)))
	maxCapH := max(dstH, int(math.Ceil(float64(scrollMaxHeight)*scale)))

	if p.canvas == nil || p.canvas.Bounds().Dx() != dstW {
		initH := max(dstH, min(maxCapH, 512))
		p.canvas = image.NewRGBA(image.Rect(0, 0, dstW, initH))
		p.scaledHeight = 0
	} else if p.canvas.Bounds().Dy() < dstH {
		growH := min(maxCapH, max(dstH, p.canvas.Bounds().Dy()*2))
		next := image.NewRGBA(image.Rect(0, 0, dstW, growH))
		if p.scaledHeight > 0 {
			draw.Draw(next, image.Rect(0, 0, dstW, p.scaledHeight), p.canvas, p.canvas.Bounds().Min, draw.Src)
		}
		p.canvas = next
	}

	var dstTop, srcTop int
	if p.scaledHeight > 0 && dirtySrcTop > 0 {
		dstTop = min(p.scaledHeight, max(0, int(math.Floor(float64(dirtySrcTop)*scale))-2))
		if dstTop >= dstH {
			dstTop = max(0, dstH-1)
		}
		srcTop = min(srcH-1, max(0, int(math.Round(float64(dstTop)/scale))))
	}

	xdraw.ApproxBiLinear.Scale(
		p.canvas,
		image.Rect(0, dstTop, dstW, dstH),
		src,
		image.Rect(b.Min.X, b.Min.Y+srcTop, b.Max.X, b.Max.Y),
		xdraw.Src,
		nil,
	)
	p.scaledHeight = dstH

	viewTop := max(0, dstH-scrollPreviewImageMaxHeight)
	cropped := viewTop > 0
	view := p.canvas.SubImage(image.Rect(0, viewTop, dstW, dstH))

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, view, &jpeg.Options{Quality: scrollPreviewJPEGQuality}); err != nil {
		return nil, false, err
	}
	return buf.Bytes(), cropped, nil
}

// createScrollPreview creates the floating live preview window shown beside
// the scrolling-capture region.
func (a *App) createScrollPreview() {
	win := mygo.NewWindow(mygo.WindowOptions{
		Page:              mygo.PageOptions{Session: a.pageSession},
		Title:             "Pinstill 滚动预览",
		Width:             scrollPreviewWidth,
		Height:            scrollPreviewMinHeight,
		Hidden:            true,
		Panel:             true,
		Frameless:         true,
		AlwaysOnTop:       true,
		DisableResize:     true,
		DisableMinimize:   true,
		DisableMaximize:   true,
		DisableFullScreen: true,
		BackgroundColor:   "#141412",
		URL:               "/scroll-preview.html",
	})
	win.OnClose(func(e *mygo.CloseEvent) {
		a.mu.Lock()
		quitting := a.quitting
		var sessionID string
		if a.scroll != nil {
			sessionID = a.scroll.id
		}
		a.mu.Unlock()
		if quitting {
			return
		}
		e.PreventDefault()
		if sessionID != "" {
			go func() {
				if err := a.setScrollPreviewVisibleFor(sessionID, false); err != nil {
					log.Printf("pinstill: hide scroll preview: %v", err)
				}
			}()
		} else {
			win.Hide()
		}
	})
	win.SetContentProtection(true)
	win.SetSkipTaskbar(true)
	win.SetVisibleOnAllWorkspaces(true)
	a.mu.Lock()
	a.scrollPreview = win
	a.mu.Unlock()
}

func (a *App) placeScrollPreview(region capture.Rect, controlBounds mygo.Rectangle) {
	a.mu.Lock()
	win := a.scrollPreview
	a.mu.Unlock()
	if win == nil || win.IsDestroyed() {
		return
	}
	display := mygo.Screen.DisplayMatching(mygo.Rectangle{
		X: int(region.X), Y: int(region.Y), Width: int(region.Width), Height: int(region.Height),
	})
	area := display.WorkArea
	if area.Width <= 0 || area.Height <= 0 {
		area = display.Bounds
	}
	win.SetBounds(scrollPreviewBounds(region, area, controlBounds))
}

func (a *App) showScrollPreview() {
	a.mu.Lock()
	win := a.scrollPreview
	a.mu.Unlock()
	if win == nil || win.IsDestroyed() {
		return
	}
	win.SetContentProtection(true)
	win.ShowInactive()
}

func (a *App) hideScrollPreview() {
	a.mu.Lock()
	win := a.scrollPreview
	a.mu.Unlock()
	if win != nil && !win.IsDestroyed() {
		win.Hide()
	}
}

func (a *App) scrollPreviewVisible() bool {
	a.mu.Lock()
	win := a.scrollPreview
	a.mu.Unlock()
	return win != nil && !win.IsDestroyed() && win.IsVisible()
}

func (a *App) setScrollPreviewVisible(session *scrollSession, visible bool) error {
	if session == nil {
		return errors.New("没有进行中的滚动截图")
	}
	session.mu.Lock()
	if session.stopped {
		session.mu.Unlock()
		return errors.New("滚动截图会话已结束")
	}
	session.previewHidden = !visible
	session.mu.Unlock()

	a.runScrollUI(func() {
		if !a.scrollResultIsCurrent(session) || session.isStopped() {
			return
		}
		if visible {
			a.showScrollPreview()
		} else {
			a.hideScrollPreview()
		}
	})
	a.emitScrollProgress(session)
	return nil
}
