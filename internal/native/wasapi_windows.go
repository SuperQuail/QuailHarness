package native

import (
	"context"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Windows SDK's MMDeviceAPI.h and AudioClient.h interfaces. Slots include
// the three IUnknown methods. Every interface stays on the capture thread.
type audioCOM struct{ vtable *[15]uintptr }

var (
	createAudioCOM = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	deviceClass    = windows.GUID{Data1: 0xbcde0395, Data2: 0xe52f, Data3: 0x467c, Data4: [8]byte{0x8e, 0x3d, 0xc4, 0x57, 0x92, 0x91, 0x69, 0x2e}}
	enumeratorID   = windows.GUID{Data1: 0xa95664d2, Data2: 0x9614, Data3: 0x4f35, Data4: [8]byte{0xa7, 0x46, 0xde, 0x8d, 0xb6, 0x36, 0x17, 0xe6}}
	audioClientID  = windows.GUID{Data1: 0x1cb9ad4c, Data2: 0xdbfa, Data3: 0x4c32, Data4: [8]byte{0xb1, 0x78, 0xc2, 0xf5, 0x68, 0xa7, 0x03, 0xb2}}
	captureID      = windows.GUID{Data1: 0xc8adbd64, Data2: 0xe71e, Data3: 0x48a0, Data4: [8]byte{0xa4, 0xde, 0x18, 0x5c, 0x39, 0x5c, 0xd3, 0x17}}
)

func audioError(hr uintptr) error {
	switch uint32(hr) {
	case 0x80070005: // E_ACCESSDENIED
		return os.ErrPermission
	case 0x80070490: // E_NOTFOUND
		return os.ErrNotExist
	}
	if int32(hr) < 0 {
		return syscall.Errno(uint32(hr))
	}
	return nil
}

//go:uintptrescapes
func (a *audioCOM) call(slot int, args ...uintptr) error {
	hr, _, _ := syscall.SyscallN(a.vtable[slot], append([]uintptr{uintptr(unsafe.Pointer(a))}, args...)...)
	return audioError(hr)
}

func (a *audioCOM) release() { _ = a.call(2) }

// Ask the Windows audio engine to convert the default input to the ASR
// format in shared mode. Never select a render endpoint or loopback capture.
func (client *audioCOM) initialize() error {
	const (
		autoConvertPCM = 0x80000000
		srcQuality     = 0x08000000
		duration       = 200 * 10000 // 200 ms in 100 ns units
	)
	format := struct { // WAVEFORMATEX
		tag, channels        uint16
		rate, bytesPerSecond uint32
		align, bits, extra   uint16
	}{1, 1, 16000, 32000, 2, 16, 0}
	if unsafe.Sizeof(uintptr(0)) == 4 {
		// Both REFERENCE_TIME arguments occupy two words on 32-bit Windows.
		return client.call(3, 0, autoConvertPCM|srcQuality, duration, 0, 0, 0, uintptr(unsafe.Pointer(&format)), 0)
	}
	return client.call(3, 0, autoConvertPCM|srcQuality, duration, 0, uintptr(unsafe.Pointer(&format)), 0)
}

func capturePCM(ctx context.Context, allowed func() bool, write func([]byte) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil && err != syscall.Errno(1) { // S_FALSE also needs CoUninitialize
		return err
	}
	defer windows.CoUninitialize()
	var enumerator, device, client, capture *audioCOM
	hr, _, _ := createAudioCOM.Call(uintptr(unsafe.Pointer(&deviceClass)), 0, windows.CLSCTX_INPROC_SERVER,
		uintptr(unsafe.Pointer(&enumeratorID)), uintptr(unsafe.Pointer(&enumerator)))
	if err := audioError(hr); err != nil {
		return err
	}
	defer enumerator.release()
	// IMMDeviceEnumerator.GetDefaultAudioEndpoint(eCapture, eConsole)
	if err := enumerator.call(4, 1, 0, uintptr(unsafe.Pointer(&device))); err != nil {
		return err
	}
	defer device.release()
	const clsctxAll = 0x17
	if err := device.call(3, uintptr(unsafe.Pointer(&audioClientID)), clsctxAll, 0, uintptr(unsafe.Pointer(&client))); err != nil {
		return err
	}
	defer client.release()
	if err := client.initialize(); err != nil {
		return err
	}
	if err := client.call(14, uintptr(unsafe.Pointer(&captureID)), uintptr(unsafe.Pointer(&capture))); err != nil {
		return err
	}
	defer capture.release()
	if ctx.Err() != nil || !allowed() {
		return context.Canceled
	}
	if err := client.call(10); err != nil { // IAudioClient.Start
		return err
	}
	defer client.call(11) // IAudioClient.Stop

	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	last := time.Now()
	buf := make([]byte, 0, 6400)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if !allowed() {
				return context.Canceled
			}
			pcm, err := capture.readPackets(buf[:0])
			if err != nil {
				return err
			}
			if len(pcm) == 0 {
				if time.Since(last) > 3*time.Second {
					return os.ErrDeadlineExceeded
				}
				continue
			}
			last = time.Now()
			if err := write(pcm); err != nil {
				return err
			}
		}
	}
}

// Release each WASAPI packet before any potentially blocking I/O. A silent
// packet has a duration but its data pointer need not be readable.
func (capture *audioCOM) readPackets(buf []byte) ([]byte, error) {
	const silent = 2
	for len(buf) < 6400 {
		var p *byte
		var frames, flags uint32
		if err := capture.call(3, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&frames)), uintptr(unsafe.Pointer(&flags)), 0, 0); err != nil {
			return nil, err
		}
		if frames == 0 {
			break
		}
		if flags&silent != 0 {
			buf = append(buf, make([]byte, 2*frames)...)
		} else if p != nil {
			buf = append(buf, unsafe.Slice(p, 2*frames)...)
		}
		if err := capture.call(4, uintptr(frames)); err != nil {
			return nil, err
		}
	}
	return buf, nil
}
