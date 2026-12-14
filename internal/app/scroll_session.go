package app

import (
	"errors"
	"time"

	"github.com/echoVic/Pinstill/internal/capture"
	"github.com/egoist/mygo"
)

// Native window calls wait on the UI thread. Serialize the identity check and
// presentation there, without holding a mutex while waiting for that thread.
func (a *App) runScrollUI(fn func()) {
	if a.scrollUI != nil {
		a.scrollUI(fn)
		return
	}
	a.mu.Lock()
	native := a.control != nil || a.scrollFrame != nil || a.scrollPreview != nil || a.result != nil
	a.mu.Unlock()
	if native {
		mygo.RunOnMain(fn)
	} else {
		fn()
	}
}

func (a *App) scrollResultIsCurrent(session *scrollSession) bool {
	a.mu.Lock()
	active := a.scroll == session && !a.quitting
	a.mu.Unlock()
	if !active {
		return false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	return !session.cancelled
}

func (a *App) currentScroll(id string) (*scrollSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if id == "" || a.scroll == nil || a.scroll.id != id {
		return nil, errors.New("滚动截图会话已结束")
	}
	return a.scroll, nil
}

func (a *App) setScrollPausedFor(id string, paused bool) error {
	a.scrollMu.Lock()
	defer a.scrollMu.Unlock()
	if _, err := a.currentScroll(id); err != nil {
		return err
	}
	return a.setScrollPaused(paused)
}

func (a *App) setScrollPreviewVisibleFor(id string, visible bool) error {
	a.scrollMu.Lock()
	defer a.scrollMu.Unlock()
	session, err := a.currentScroll(id)
	if err != nil {
		return err
	}
	return a.setScrollPreviewVisible(session, visible)
}

func (a *App) setScrollAutoFor(id string, enabled bool) error {
	a.scrollMu.Lock()
	defer a.scrollMu.Unlock()
	if _, err := a.currentScroll(id); err != nil {
		return err
	}
	return a.setScrollAuto(enabled)
}

func (a *App) finishScrollFor(id, action string) error {
	if id == "" {
		return errors.New("滚动截图会话已结束")
	}
	return a.finishScrollIdentity(id, action)
}

func (a *App) withScrollChromeHidden(session *scrollSession, hide, show func(), shot func() error, delay time.Duration) error {
	active := false
	a.runScrollUI(func() {
		active = a.scrollResultIsCurrent(session) && !session.isStopped()
		if active {
			hide()
		}
	})
	if !active {
		return errors.New("滚动截图会话已结束")
	}
	defer func() {
		a.runScrollUI(func() {
			if a.scrollResultIsCurrent(session) && !session.isStopped() {
				show()
			}
		})
	}()
	if delay > 0 {
		time.Sleep(delay)
	}
	return shot()
}

type scrollControlChrome interface {
	IsDestroyed() bool
	IsVisible() bool
	Bounds() mygo.Rectangle
	Hide()
	ShowInactive()
}

func (a *App) captureScrollFrame(session *scrollSession) ([]byte, error) {
	a.mu.Lock()
	control := a.control
	preview := a.scrollPreview
	a.mu.Unlock()
	var controlChrome, previewChrome scrollControlChrome
	if control != nil {
		controlChrome = control
	}
	if preview != nil {
		previewChrome = preview
	}
	return a.captureScrollFrameWithChrome(session, controlChrome, previewChrome, 20*time.Millisecond)
}

func (a *App) captureScrollFrameWith(session *scrollSession, control scrollControlChrome, delay time.Duration) ([]byte, error) {
	return a.captureScrollFrameWithChrome(session, control, nil, delay)
}

func (a *App) captureScrollFrameWithChrome(session *scrollSession, control, preview scrollControlChrome, delay time.Duration) ([]byte, error) {
	active := false
	hideControl := false
	hidePreview := false
	a.runScrollUI(func() {
		active = a.scrollResultIsCurrent(session) && !session.isStopped()
		if !active {
			return
		}
		if control != nil && !control.IsDestroyed() && control.IsVisible() {
			b := control.Bounds()
			hideControl = regionIntersects(b.X, b.Y, b.Width, b.Height, session.region)
		}
		if preview != nil && !preview.IsDestroyed() && preview.IsVisible() {
			b := preview.Bounds()
			hidePreview = regionIntersects(b.X, b.Y, b.Width, b.Height, session.region)
		}
	})
	if !active {
		return nil, errors.New("滚动截图会话已结束")
	}
	if !hideControl && !hidePreview {
		// scrollFrame sits 2px outside session.region, has no shadow, and uses
		// content protection, so neither it nor non-overlapping floating
		// windows need to flicker off/on between frames.
		return a.captureRegion(session.region, capture.CaptureOptions{BackingScale: session.backingScale})
	}
	var data []byte
	err := a.withScrollChromeHidden(session, func() {
		if hideControl && !control.IsDestroyed() {
			control.Hide()
		}
		if hidePreview && !preview.IsDestroyed() {
			preview.Hide()
		}
	}, func() {
		if hideControl && !control.IsDestroyed() {
			control.ShowInactive()
		}
		if hidePreview && !preview.IsDestroyed() && !session.isPreviewHidden() {
			preview.ShowInactive()
		}
	}, func() (err error) {
		data, err = a.captureRegion(session.region, capture.CaptureOptions{BackingScale: session.backingScale})
		return err
	}, delay)
	return data, err
}
