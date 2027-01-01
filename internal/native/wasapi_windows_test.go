package native

import (
	"bytes"
	"encoding/binary"
	"os"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Exercise the COM ABI with in-memory stubs. None of these tests activates
// a real endpoint or requires Windows microphone access.
func TestCapturePCMFormat(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("64-bit COM callback signature")
	}
	client := audioCOM{vtable: new([15]uintptr)}
	var valid bool
	client.vtable[3] = windows.NewCallback(func(_ *audioCOM, mode, flags, duration, period uintptr, format *[18]byte, session uintptr) uintptr {
		u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
		valid = mode == 0 && flags&0x80000000 != 0 && flags&0x20000 == 0 && duration == 2000000 && period == 0 && session == 0 &&
			u16(format[:]) == 1 && u16(format[2:]) == 1 && u32(format[4:]) == 16000 && u32(format[8:]) == 32000 &&
			u16(format[12:]) == 2 && u16(format[14:]) == 16 && u16(format[16:]) == 0
		return 0
	})
	if err := client.initialize(); err != nil || !valid {
		t.Fatalf("expected shared microphone in mono 16 kHz PCM16: %v", err)
	}
}

func TestMicrophonePacketsAndRelease(t *testing.T) {
	capture := audioCOM{vtable: new([15]uintptr)}
	data := []byte{0x10, 0x05, 0x03, 0xfc}
	var packets, releases int
	capture.vtable[3] = windows.NewCallback(func(_ *audioCOM, p **byte, frames, flags *uint32, _, _ uintptr) uintptr {
		if packets != releases {
			return 0x80004005
		}
		packets++
		switch packets {
		case 1:
			*p, *frames = &data[0], 2
		case 2:
			*flags, *frames = 2, 1 // silent packet without a data pointer
		default:
			*frames = 0
			return 0x08890001 // AUDCLNT_S_BUFFER_EMPTY
		}
		return 0
	})
	capture.vtable[4] = windows.NewCallback(func(_ *audioCOM, frames uintptr) uintptr {
		if frames != uintptr(3-packets) {
			return 0x80004005
		}
		clear(data)
		releases++
		return 0
	})
	pcm, err := capture.readPackets(nil)
	if err != nil || releases != 2 || !bytes.Equal(pcm, []byte{0x10, 0x05, 0x03, 0xfc, 0, 0}) {
		t.Fatalf("got %v, released %d packets: %v", pcm, releases, err)
	}
	if audioError(0x80070005) != os.ErrPermission || audioError(0x80070490) != os.ErrNotExist || audioError(0x88890004) != syscall.Errno(0x88890004) {
		t.Fatal("capture error mapping failed")
	}
}
