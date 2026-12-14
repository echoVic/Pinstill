package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"strings"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func selftestRenderTextImage(lines []string) *image.RGBA {
	faceFont, err := opentype.Parse(goregular.TTF)
	selftestCheckError(err)
	face, err := opentype.NewFace(faceFont, &opentype.FaceOptions{Size: 42, DPI: 72})
	selftestCheckError(err)
	defer face.Close()
	img := image.NewRGBA(image.Rect(0, 0, 640, 200))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	drawer := font.Drawer{Dst: img, Src: image.NewUniform(color.Black), Face: face}
	for i, line := range lines {
		drawer.Dot = fixed.P(24, 70+i*74)
		drawer.DrawString(line)
	}
	return img
}

func selftestTextPNG(lines []string) []byte {
	var buf bytes.Buffer
	selftestCheckError(png.Encode(&buf, selftestRenderTextImage(lines)))
	return buf.Bytes()
}

func selftestTextJPEG(lines []string) []byte {
	var buf bytes.Buffer
	selftestCheckError(jpeg.Encode(&buf, selftestRenderTextImage(lines), &jpeg.Options{Quality: 92}))
	return buf.Bytes()
}

func (a *App) selftestTranslateOCR() {
	selftestRequire(a.translate != nil, "translate window missing")
	if a.main != nil {
		a.main.Hide()
	}
	a.ShowTranslate()

	readyDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(readyDeadline) {
		if a.translate.IsVisible() {
			ready := selftestValue(a.translate.Page().Eval(`Boolean(document.getElementById('source') && document.getElementById('clear'))`))
			if ready == true {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	selftestRequire(a.translate.IsVisible(), "translate window did not become visible")

	type pasteCase struct {
		name     string
		mime     string
		filename string
		data     []byte
		want     string
	}
	cases := []pasteCase{
		{
			name:     "paste1",
			mime:     "image/png",
			filename: "clip1.png",
			data:     selftestTextPNG([]string{"Paste PNG check", "First line"}),
			want:     "paste png check",
		},
		{
			name:     "paste2",
			mime:     "image/jpeg",
			filename: "clip2.jpg",
			data:     selftestTextJPEG([]string{"Paste JPEG check", "Second line"}),
			want:     "paste jpeg check",
		},
		{
			name:     "paste3",
			mime:     "image/png",
			filename: "clip3.png",
			data:     selftestTextPNG([]string{"Paste third check", "Line three"}),
			want:     "paste third check",
		},
	}

	type pasteState struct {
		Source string `json:"source"`
		Status string `json:"status"`
		Error  bool   `json:"error"`
	}

	for _, tc := range cases {
		_, err := a.translate.Page().Eval(`(() => {
			document.getElementById('clear')?.click();
			return true;
		})()`)
		selftestCheckError(err)
		time.Sleep(80 * time.Millisecond)

		b64 := base64.StdEncoding.EncodeToString(tc.data)
		js := fmt.Sprintf(`(() => {
			const raw = atob(%q);
			const bytes = new Uint8Array(raw.length);
			for (let i = 0; i < raw.length; i++) bytes[i] = raw.charCodeAt(i);
			const file = new File([bytes], %q, { type: %q });
			const dt = new DataTransfer();
			dt.items.add(file);
			const ev = new Event('paste', { bubbles: true, cancelable: true });
			Object.defineProperty(ev, 'clipboardData', { value: dt });
			document.dispatchEvent(ev);
			return true;
		})()`, b64, tc.filename, tc.mime)
		selftestValue(a.translate.Page().Eval(js))

		deadline := time.Now().Add(15 * time.Second)
		matched := false
		var last pasteState
		for time.Now().Before(deadline) {
			raw := selftestValue(a.translate.Page().Eval(`JSON.stringify({
				source: document.getElementById('source')?.value ?? '',
				status: document.getElementById('status')?.textContent ?? '',
				error: Boolean(document.getElementById('status')?.classList.contains('error')),
			})`))
			rawStr, _ := raw.(string)
			if rawStr != "" {
				selftestCheckError(json.Unmarshal([]byte(rawStr), &last))
			}
			if strings.TrimSpace(last.Source) != "" && strings.Contains(strings.ToLower(last.Source), tc.want) {
				matched = true
				break
			}
			if last.Error && strings.TrimSpace(last.Source) == "" {
				selftestFail("SELFTEST translateocr: %s failed: %s\n", tc.name, last.Status)
			}
			time.Sleep(150 * time.Millisecond)
		}
		selftestRequire(matched, "%s did not populate recognized text (source=%q status=%q)", tc.name, last.Source, last.Status)
		fmt.Printf("SELFTEST translateocr: %s=ok text=%q\n", tc.name, strings.ReplaceAll(strings.TrimSpace(last.Source), "\n", " / "))
	}

	a.translate.Hide()
	selftestExit(0)
}
