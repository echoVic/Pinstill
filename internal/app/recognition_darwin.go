//go:build darwin

package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/echoVic/Pinstill/internal/imagebudget"
)

const (
	visionHelperArg       = "--pinstill-vision-helper"
	visionHelperEnv       = "PINSTILL_VISION_HELPER"
	visionHelperMaxHeader = 8 << 10
	visionHelperMaxResp   = 4 << 20
)

type visionHelperRequest struct {
	Kind      string   `json:"kind"`
	Languages []string `json:"languages"`
}

type visionHelperResponse struct {
	Values []string `json:"values,omitempty"`
	Error  string   `json:"error,omitempty"`
}

var visionInProcess = recognizeWithVisionInProcess

// MaybeRunVisionHelper reports whether the current process was launched as an
// isolated Vision recognition helper and has already completed its work.
func MaybeRunVisionHelper() bool {
	if len(os.Args) != 2 || os.Args[1] != visionHelperArg || os.Getenv(visionHelperEnv) != "1" {
		return false
	}
	out := os.NewFile(3, "vision-result")
	runVisionHelperIO(os.Stdin, out)
	return true
}

func runVisionHelperIO(in io.Reader, out io.WriteCloser) {
	if out != nil {
		defer out.Close()
	}
	writeResponse := func(resp visionHelperResponse) {
		if out == nil {
			return
		}
		_ = json.NewEncoder(out).Encode(resp)
	}
	if in == nil {
		writeResponse(visionHelperResponse{Error: "无效的识别输入"})
		return
	}
	br := bufio.NewReaderSize(in, visionHelperMaxHeader)
	headerLine, err := br.ReadSlice('\n')
	if err != nil {
		writeResponse(visionHelperResponse{Error: "识别请求头无效"})
		return
	}
	var req visionHelperRequest
	if err := json.Unmarshal(headerLine, &req); err != nil {
		writeResponse(visionHelperResponse{Error: "识别请求解析失败"})
		return
	}
	if req.Kind != "ocr" && req.Kind != "qr" {
		writeResponse(visionHelperResponse{Error: "未知的识别类型"})
		return
	}
	pngBytes, err := io.ReadAll(io.LimitReader(br, imagebudget.MaxEncodedBytes+1))
	if err != nil {
		writeResponse(visionHelperResponse{Error: "读取识别图片失败"})
		return
	}
	if len(pngBytes) == 0 {
		writeResponse(visionHelperResponse{Error: "识别图片为空"})
		return
	}
	if len(pngBytes) > imagebudget.MaxEncodedBytes {
		writeResponse(visionHelperResponse{Error: "截图 PNG 超过 64 MiB 限制"})
		return
	}
	values, err := visionInProcess(context.Background(), req.Kind, req.Languages, pngBytes)
	if err != nil {
		writeResponse(visionHelperResponse{Error: err.Error()})
		return
	}
	writeResponse(visionHelperResponse{Values: values})
}

func visionHelperChildEnv(environ []string) []string {
	env := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if key == visionHelperEnv || key == "PINSTILL_SELFTEST" || strings.HasPrefix(key, "PINSTILL_SELFTEST_") {
			continue
		}
		env = append(env, entry)
	}
	return append(env, visionHelperEnv+"=1")
}

func shouldRetryVisionSubprocess(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "异常退出") || strings.Contains(msg, "CRImageReaderError")
}

func recognizeWithVision(ctx context.Context, kind string, languages []string, data []byte) ([]string, error) {
	values, err := recognizeWithVisionSubprocess(ctx, kind, languages, data)
	if err != nil && ctx.Err() == nil && shouldRetryVisionSubprocess(err) {
		return recognizeWithVisionSubprocess(ctx, kind, languages, data)
	}
	return values, err
}

func recognizeWithVisionSubprocess(ctx context.Context, kind string, languages []string, data []byte) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("无法定位本机识别进程: %w", err)
	}
	header, err := json.Marshal(visionHelperRequest{Kind: kind, Languages: languages})
	if err != nil {
		return nil, errors.New("无法准备识别请求")
	}
	header = append(header, '\n')

	resR, resW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("无法创建识别通信管道: %w", err)
	}

	cmd := exec.CommandContext(ctx, exe, visionHelperArg)
	cmd.Env = visionHelperChildEnv(os.Environ())
	cmd.Stdin = io.MultiReader(bytes.NewReader(header), bytes.NewReader(data))
	cmd.ExtraFiles = []*os.File{resW}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second

	if err := cmd.Start(); err != nil {
		_ = resR.Close()
		_ = resW.Close()
		return nil, fmt.Errorf("无法启动本机识别进程: %w", err)
	}
	_ = resW.Close()
	defer resR.Close()

	rawResp, readErr := io.ReadAll(io.LimitReader(resR, visionHelperMaxResp))
	waitErr := cmd.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if readErr == nil && len(bytes.TrimSpace(rawResp)) > 0 {
		var resp visionHelperResponse
		if err := json.Unmarshal(rawResp, &resp); err == nil {
			if resp.Error != "" {
				return nil, errors.New(resp.Error)
			}
			if waitErr == nil {
				return resp.Values, nil
			}
		}
	}
	return nil, errors.New("macOS Vision 识别进程异常退出")
}

var visionQR = sync.OnceValues(func() (objc.ID, error) {
	const framework = "/System/Library/Frameworks/Vision.framework/Vision"
	library, err := purego.Dlopen(framework, purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return 0, errors.New("无法载入 macOS Vision 框架")
	}
	symbol, err := purego.Dlsym(library, "VNBarcodeSymbologyQR")
	if err != nil || symbol == 0 {
		return 0, errors.New("macOS Vision 二维码识别不可用")
	}
	return **(**objc.ID)(unsafe.Pointer(&symbol)), nil
})

func visionAutorelease() func() {
	runtime.LockOSThread()
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(objc.RegisterName("new"))
	return func() {
		pool.Send(objc.RegisterName("drain"))
		runtime.UnlockOSThread()
	}
}

func recognizeWithVisionInProcess(ctx context.Context, kind string, languages []string, data []byte) ([]string, error) {
	qr, err := visionQR()
	if err != nil {
		return nil, err
	}
	releasePool := visionAutorelease()
	defer releasePool()
	newObject := objc.RegisterName("new")
	releaseObject := objc.RegisterName("release")
	addObject := objc.RegisterName("addObject:")
	array := objc.ID(objc.GetClass("NSMutableArray"))
	arrayOfOptions := array.Send(objc.RegisterName("array"))
	if kind == "ocr" {
		stringClass := objc.ID(objc.GetClass("NSString"))
		for _, language := range languages {
			value := stringClass.Send(objc.RegisterName("stringWithUTF8String:"), language)
			arrayOfOptions.Send(addObject, value)
		}
	} else {
		arrayOfOptions.Send(addObject, qr)
	}

	var request objc.ID
	if kind == "ocr" {
		const accurateRecognitionLevel = 0
		const multilingualRecognitionRevision = 3
		request = objc.ID(objc.GetClass("VNRecognizeTextRequest")).Send(newObject)
		request.Send(objc.RegisterName("setRecognitionLevel:"), accurateRecognitionLevel)
		request.Send(objc.RegisterName("setRevision:"), multilingualRecognitionRevision)
		request.Send(objc.RegisterName("setRecognitionLanguages:"), arrayOfOptions)
	} else {
		request = objc.ID(objc.GetClass("VNDetectBarcodesRequest")).Send(newObject)
		request.Send(objc.RegisterName("setSymbologies:"), arrayOfOptions)
	}
	if request == 0 {
		return nil, errors.New("无法初始化 macOS Vision 识别")
	}
	defer request.Send(releaseObject)

	imageData := objc.ID(objc.GetClass("NSData")).Send(objc.RegisterName("dataWithBytes:length:"), unsafe.Pointer(unsafe.SliceData(data)), len(data))
	runtime.KeepAlive(data)
	options := objc.ID(objc.GetClass("NSDictionary")).Send(objc.RegisterName("dictionary"))
	handler := objc.ID(objc.GetClass("VNImageRequestHandler")).Send(objc.RegisterName("alloc")).Send(objc.RegisterName("initWithData:options:"), imageData, options)
	if handler == 0 {
		return nil, errors.New("macOS Vision 无法读取截图")
	}
	defer handler.Send(releaseObject)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	requests := array.Send(objc.RegisterName("arrayWithObject:"), request)
	cancelled := make(chan struct{})
	stopCancellation := context.AfterFunc(ctx, func() {
		defer close(cancelled)
		releasePool := visionAutorelease()
		defer releasePool()
		request.Send(objc.RegisterName("cancel"))
	})
	var visionError objc.ID
	succeeded := objc.Send[bool](handler, objc.RegisterName("performRequests:error:"), requests, unsafe.Pointer(&visionError))
	if !stopCancellation() {
		<-cancelled
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !succeeded {
		if message := visionString(visionError.Send(objc.RegisterName("localizedDescription"))); message != "" {
			return nil, errors.New(message)
		}
		return nil, errors.New("macOS Vision 识别失败")
	}
	return visionValues(request.Send(objc.RegisterName("results")), kind), nil
}

func visionValues(results objc.ID, kind string) []string {
	count := int(results.Send(objc.RegisterName("count")))
	atIndex := objc.RegisterName("objectAtIndex:")
	bestCandidates := objc.RegisterName("topCandidates:")
	firstObject := objc.RegisterName("firstObject")
	textValue := objc.RegisterName("string")
	qrValue := objc.RegisterName("payloadStringValue")
	values := make([]string, 0, count)
	for index := range count {
		observation := results.Send(atIndex, index)
		var value objc.ID
		if kind == "ocr" {
			value = observation.Send(bestCandidates, 1).Send(firstObject).Send(textValue)
		} else {
			value = observation.Send(qrValue)
		}
		if text := visionString(value); text != "" {
			if kind == "qr" || strings.TrimSpace(text) != "" {
				values = append(values, text)
			}
		}
	}
	return values
}

func visionString(value objc.ID) string {
	const utf8 = 4
	size := int(value.Send(objc.RegisterName("lengthOfBytesUsingEncoding:"), utf8))
	if size <= 0 {
		return ""
	}
	data := objc.Send[unsafe.Pointer](value, objc.RegisterName("UTF8String"))
	if data == nil {
		return ""
	}
	return string(unsafe.Slice((*byte)(data), size))
}
