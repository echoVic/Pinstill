//go:build darwin

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/echoVic/Pinstill/internal/imagebudget"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func TestMain(m *testing.M) {
	if MaybeRunVisionHelper() {
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestVisionExtractsSeparateTextLines(t *testing.T) {
	faceFont, err := opentype.Parse(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(faceFont, &opentype.FaceOptions{Size: 42, DPI: 72})
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()
	imageData := image.NewRGBA(image.Rect(0, 0, 640, 200))
	draw.Draw(imageData, imageData.Bounds(), image.White, image.Point{}, draw.Src)
	drawer := font.Drawer{Dst: imageData, Src: image.NewUniform(color.Black), Face: face}
	drawer.Dot = fixed.P(24, 70)
	drawer.DrawString("Pinstill OCR test")
	drawer.Dot = fixed.P(24, 144)
	drawer.DrawString("Copy these words")
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, imageData); err != nil {
		t.Fatal(err)
	}
	result, err := recognizePNG(context.Background(), "ocr", "中英文混合", encoded.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "Pinstill OCR test\nCopy these words" {
		t.Fatalf("OCR = %q", result.Text)
	}
}

func TestVisionDecodesMultipleQRs(t *testing.T) {
	const fixture = "iVBORw0KGgoAAAANSUhEUgAAAooAAAETAQAAAACZjho3AAADLklEQVR42u2cXeqjShDFz4mB9k130NlJZ2Pjx39lZiftDvStBfXMgwnM3Gty4TLM0EMVIhLo30MV9dVVhMIvlscFv1wMaUhDGtKQhjSkIQ1pSEMa0pCGNOSfRI4kWY4sR/KmEiJJdqbLvxfZSju85qAEJsBJiqbLvxgpssPYluPFxa+FHUaWp2dmkrzOxEzWIEneTZe5Iv0Ffl/YVp+8O0hCNbAOK1BImkyXOSPHDmjgP2Vw8o75LvXFBMy8mi6zRFLqMHZAX8UvjB280oeTla5zu9Wmy3yRPXkBGhcboAGwkLx9OPpYAcx302VeSOhfEikpodU7mYKkYsKRxIvXL08ZzDy59ONtCfHWl8DCzkUsN5XjaTZ/kASCmwLm+0ayNl1miPTFzEKPbgm7i2JgCc638wwuaa36terXZ5AYTJcZIr+V+MYbFfsSwNi5B897tPl+BVhjq7H5Yatxna0fzzCPR7jI5JX8DjQutgl8l8dRDcfHCqzVUFgez9LirSKAVhEutsnv8FI8q98mACgmoHoGc6vc8szjZFDyLAH49qjZlvPuLKzVsAIa20KDNGze8niO3Vkv7S62CW3yfToc/NTHNWgKAKShkFBprWQ+nmU/HpkAgJKS1wcBsAJHiS7rx3NFqvRbpf0VzMXbccd+MjtDNVwRWIe1Gn4enJku84rqSr6DV/J9QgO/493N2xRWhB/Cu0X1LLsz+A5onDr4Dn4H+LZWr1RMOGI7cFjfLJ5fHk/+eHYXGxffmPsHNy+moCloglVuefo4FeHUK8LpmJPyvH579ePFhGIKx9ssnuvsLFLq4PvjQsadR/UgqdCwIgBBk+VxZLzLigZo01G6Pz9wvgMDOPXAgzU223NDvrusHcaLi81yYwKW0H04+1pyC9fXdavpMr9dVuiYjwM9b1/n/fhrgrbVYZ2Jf27CmC4zQy5hB76clKB3G63SgGpw02OrA6re5uMZI8cLxssrtrfnGxHHDsx833gvpsfVfDzfaal2p17an8Wb7/U/xGr1jO7cABfhtDvtLlL/eQljFs8QSft/IkMa0pCGNKQhDWlIQxrSkIY0pCEN+buQ3wEQdt5X3L9PFAAAAABJRU5ErkJggg=="
	encoded, err := base64.StdEncoding.DecodeString(fixture)
	if err != nil {
		t.Fatal(err)
	}
	result, err := recognizePNG(context.Background(), "qr", "", encoded)
	if err != nil {
		t.Fatal(err)
	}
	const web = "https://example.test/pinstill?a=1"
	if len(result.Codes) != 2 {
		t.Fatalf("QR codes = %+v", result.Codes)
	}
	got := make(map[string]string)
	for _, code := range result.Codes {
		got[code.Text] = code.URL
	}
	if got[web] != web {
		t.Fatalf("web QR missing: %+v", got)
	}
	if target, ok := got["Pinstill QR text"]; !ok || target != "" {
		t.Fatalf("plain text QR missing or incorrectly linkable: %+v", got)
	}
}

func renderTestTextPNG(t *testing.T, lines []string) []byte {
	t.Helper()
	faceFont, err := opentype.Parse(goregular.TTF)
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(faceFont, &opentype.FaceOptions{Size: 42, DPI: 72})
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()
	imageData := image.NewRGBA(image.Rect(0, 0, 640, 200))
	draw.Draw(imageData, imageData.Bounds(), image.White, image.Point{}, draw.Src)
	drawer := font.Drawer{Dst: imageData, Src: image.NewUniform(color.Black), Face: face}
	for i, line := range lines {
		drawer.Dot = fixed.P(24, 70+i*74)
		drawer.DrawString(line)
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, imageData); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func TestVisionRepeatedOCRCallsSucceed(t *testing.T) {
	samples := [][]string{
		{"First paste check", "Line two"},
		{"Second paste check", "Another line"},
		{"Third paste check", "Line three"},
	}
	for i, lines := range samples {
		want := strings.Join(lines, "\n")
		result, err := recognizePNG(context.Background(), "ocr", "中英文混合", renderTestTextPNG(t, lines))
		if err != nil {
			t.Fatalf("call %d recognizePNG() error = %v", i+1, err)
		}
		if result.Text != want {
			t.Fatalf("call %d OCR = %q, want %q", i+1, result.Text, want)
		}
	}
}

type nopWriteCloser struct {
	bytes.Buffer
	closed bool
}

func (n *nopWriteCloser) Close() error {
	n.closed = true
	return nil
}

func TestVisionHelperIPC(t *testing.T) {
	orig := visionInProcess
	t.Cleanup(func() { visionInProcess = orig })

	t.Run("success round trip", func(t *testing.T) {
		var gotKind string
		var gotLangs []string
		var gotData []byte
		visionInProcess = func(_ context.Context, kind string, languages []string, data []byte) ([]string, error) {
			gotKind = kind
			gotLangs = slices.Clone(languages)
			gotData = slices.Clone(data)
			return []string{"hello", "world"}, nil
		}

		header, _ := json.Marshal(visionHelperRequest{Kind: "ocr", Languages: []string{"zh-Hans", "en-US"}})
		payload := []byte("fake-png-bytes")
		in := bytes.NewReader(append(append(header, '\n'), payload...))
		out := &nopWriteCloser{}
		runVisionHelperIO(in, out)
		if !out.closed {
			t.Fatal("helper did not close output pipe")
		}
		var resp visionHelperResponse
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v (%q)", err, out.String())
		}
		if resp.Error != "" || !slices.Equal(resp.Values, []string{"hello", "world"}) {
			t.Fatalf("resp = %+v", resp)
		}
		if gotKind != "ocr" || !slices.Equal(gotLangs, []string{"zh-Hans", "en-US"}) || !bytes.Equal(gotData, payload) {
			t.Fatalf("forwarded args mismatch: kind=%q langs=%v data=%q", gotKind, gotLangs, gotData)
		}
	})

	t.Run("forwards vision error", func(t *testing.T) {
		visionInProcess = func(context.Context, string, []string, []byte) ([]string, error) {
			return nil, errors.New("boom")
		}
		out := &nopWriteCloser{}
		runVisionHelperIO(strings.NewReader("{\"kind\":\"qr\"}\npayload"), out)
		var resp visionHelperResponse
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("decode error response: %v", err)
		}
		if resp.Error != "boom" {
			t.Fatalf("resp.Error = %q, want boom", resp.Error)
		}
	})

	t.Run("rejects invalid header, unknown kind, empty, and oversized payload", func(t *testing.T) {
		cases := []struct {
			name string
			in   io.Reader
		}{
			{name: "no newline", in: strings.NewReader(`{"kind":"ocr"}`)},
			{name: "bad json", in: strings.NewReader("{bad\npng")},
			{name: "unknown kind", in: strings.NewReader("{\"kind\":\"other\"}\npng")},
			{name: "empty payload", in: strings.NewReader("{\"kind\":\"ocr\"}\n")},
			{
				name: "oversized payload",
				in: io.MultiReader(
					strings.NewReader("{\"kind\":\"ocr\"}\n"),
					io.LimitReader(neverEndingZeroReader{}, imagebudget.MaxEncodedBytes+1),
				),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				out := &nopWriteCloser{}
				runVisionHelperIO(tc.in, out)
				var resp visionHelperResponse
				if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
					t.Fatalf("decode response: %v", err)
				}
				if resp.Error == "" {
					t.Fatalf("expected error for %s, got %+v", tc.name, resp)
				}
			})
		}
	})

	t.Run("filters selftest and helper env vars", func(t *testing.T) {
		got := visionHelperChildEnv([]string{
			"PATH=/usr/bin",
			"PINSTILL_SELFTEST=scroll",
			"PINSTILL_SELFTEST_SCROLL_SIM=1",
			"PINSTILL_VISION_HELPER=0",
		})
		if slices.Contains(got, "PINSTILL_SELFTEST=scroll") ||
			slices.Contains(got, "PINSTILL_SELFTEST_SCROLL_SIM=1") ||
			slices.Contains(got, "PINSTILL_VISION_HELPER=0") {
			t.Fatalf("unfiltered env remained: %v", got)
		}
		if !slices.Contains(got, "PATH=/usr/bin") || !slices.Contains(got, "PINSTILL_VISION_HELPER=1") {
			t.Fatalf("expected env entries missing: %v", got)
		}
	})
}

type neverEndingZeroReader struct{}

func (neverEndingZeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
