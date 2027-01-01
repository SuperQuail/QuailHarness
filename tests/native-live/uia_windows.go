package main

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// UIAutomationClient.h vtable slots include IUnknown. Use only descendants
// of a verified HWND on the locked thread, never UIA's desktop or global focus.
type automation struct{ vtable *[64]uintptr }

type variant struct {
	kind         uint16
	_            [3]uint16
	value, extra uintptr
}

var (
	ole          = windows.NewLazySystemDLL("oleaut32.dll")
	allocString  = ole.NewProc("SysAllocString")
	freeString   = ole.NewProc("SysFreeString")
	clearVariant = ole.NewProc("VariantClear")
)

const (
	// IUIAutomationElement property accessors
	processID           = 20
	controlType         = 21
	currentName         = 23
	isEnabled           = 28
	currentAutomationID = 29
	isOffscreen         = 38
	boundingRectangle   = 43
	currentAriaRole     = 45

	nameProperty          = 30005
	automationIDProperty  = 30011
	buttonControl         = 50000
	editControl           = 50004
	invokePattern         = 10000
	valuePattern          = 10002
	expandCollapsePattern = 10005
	textPattern           = 10014

	collapsed = 0
	expanded  = 1
)

func newAutomation() *automation {
	// On Win64 CreatePropertyCondition takes its VARIANT indirectly.
	check(unsafe.Sizeof(variant{}) == 24)
	cls, err := windows.GUIDFromString("{FF48DBA4-60EF-4201-AA87-54103EEF594E}") // CUIAutomation
	check(err == nil)
	iid, err := windows.GUIDFromString("{30CBE57D-D9D0-452A-AB13-7AC5AC4825EE}") // IUIAutomation
	check(err == nil)
	var a *automation
	hr, _, _ := windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance").Call(
		uintptr(unsafe.Pointer(&cls)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&a)))
	check(int32(hr) >= 0 && a != nil)
	return a
}

//go:uintptrescapes
func (a *automation) result(method int, args ...uintptr) uint32 {
	hr, _, _ := syscall.SyscallN(a.vtable[method], append([]uintptr{uintptr(unsafe.Pointer(a))}, args...)...)
	return uint32(hr)
}

//go:uintptrescapes
func (a *automation) call(method int, args ...uintptr) bool {
	return a != nil && int32(a.result(method, args...)) >= 0
}

func checkUIA(operation string, hr uint32) {
	if hr != 0 { // S_OK
		fmt.Printf("UIA %s 失败，HRESULT=0x%08x\n", operation, hr)
		panic(stage)
	}
}

func (a *automation) release() { a.call(2) }

func (a *automation) number(method int) int32 {
	var n int32
	if !a.call(method, uintptr(unsafe.Pointer(&n))) {
		return -1
	}
	return n
}

func bstr(s string) uintptr {
	b, _, _ := allocString.Call(uintptr(unsafe.Pointer(wide(s))))
	check(b != 0)
	return b
}

func (a *automation) window(hwnd uintptr) *automation {
	verifyWindow(hwnd)
	var window *automation
	check(a.call(6, hwnd, uintptr(unsafe.Pointer(&window)))) // ElementFromHandle
	check(uint32(window.number(processID)) == proc.ProcessId)
	return window
}

func (a *automation) stringCondition(property uintptr, s string) *automation {
	var condition *automation
	v := variant{kind: 8, value: bstr(s)} // VT_BSTR
	defer freeString.Call(v.value)
	check(a.call(23, property, uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&condition)))) // CreatePropertyCondition
	check(condition != nil)
	return condition
}

func (a *automation) control(hwnd uintptr, id string) *automation {
	window := a.window(hwnd)
	defer window.release()
	condition := a.stringCondition(automationIDProperty, id)
	defer condition.release()
	const elementNotAvailable = 0x80040201 // UIA_E_ELEMENTNOTAVAILABLE
	for attempt := 0; ; attempt++ {
		var element *automation
		// Only a successful FindFirst with no match establishes absence.
		checkUIA("FindFirst", window.result(5, 4, uintptr(unsafe.Pointer(condition)), uintptr(unsafe.Pointer(&element)))) // TreeScope_Descendants
		if element == nil {
			return nil
		}
		// A closing dialog or panel may unmount between FindFirst and the
		// ownership check. Query the same verified window once more.
		var pid int32
		hr := element.result(processID, uintptr(unsafe.Pointer(&pid)))
		if hr == elementNotAvailable && attempt == 0 {
			element.release()
			continue
		}
		checkUIA("CurrentProcessId", hr)
		check(inJob(uint32(pid)))
		return element
	}
}

// A row label or a text child can have the same name as the menu or item.
// Match the web role on the visible element itself, within the supplied subtree.
func (a *automation) visibleNamed(parent *automation, role, name string) *automation {
	return a.named(parent, role, name, true)
}

// Use visibleOnly=false to inspect a disabled control or require absence,
// never to invoke a control.
func (a *automation) named(parent *automation, role, name string, visibleOnly bool) *automation {
	condition := a.stringCondition(nameProperty, name)
	defer condition.release()
	var elements *automation
	checkUIA("FindAll", parent.result(6, 4, uintptr(unsafe.Pointer(condition)), uintptr(unsafe.Pointer(&elements)))) // TreeScope_Descendants
	defer elements.release()
	n := elements.number(3) // IUIAutomationElementArray::get_Length
	check(n >= 0)
	for i := int32(0); i < n; i++ {
		var element *automation
		check(elements.call(4, uintptr(i), uintptr(unsafe.Pointer(&element)))) // GetElement
		check(inJob(uint32(element.number(processID))))
		if (role == "" || element.text(currentAriaRole) == role) && (!visibleOnly || element.onScreen()) {
			return element
		}
		element.release()
	}
	return nil
}

func (e *automation) onScreen() bool {
	var r windows.Rect
	return e.number(isEnabled) == 1 && e.number(isOffscreen) == 0 &&
		e.call(boundingRectangle, uintptr(unsafe.Pointer(&r))) && r.Right > r.Left && r.Bottom > r.Top
}

func (e *automation) visible(kind int32) bool {
	return e.number(controlType) == kind && e.onScreen()
}

func (e *automation) pattern(id uintptr) (*automation, uint32) {
	check(e != nil)
	var p *automation
	hr := e.result(16, id, uintptr(unsafe.Pointer(&p))) // GetCurrentPattern
	if int32(hr) < 0 {
		return nil, hr
	}
	return p, hr
}

func (e *automation) text(method int) string {
	var b *uint16
	if !e.call(method, uintptr(unsafe.Pointer(&b))) || b == nil {
		return ""
	}
	defer freeString.Call(uintptr(unsafe.Pointer(b)))
	return windows.UTF16PtrToString(b)
}

func (e *automation) value() string {
	p, _ := e.pattern(valuePattern)
	defer p.release()
	return p.text(4) // CurrentValue
}

// An unavailable ValuePattern must not be mistaken for an empty edit.
func (e *automation) emptyEdit(hwnd uintptr) bool {
	if !e.visible(editControl) {
		return false
	}
	p := e.actionPattern(hwnd, valuePattern)
	defer p.release()
	var b *uint16
	checkUIA("get_CurrentValue", p.result(4, uintptr(unsafe.Pointer(&b))))
	defer freeString.Call(uintptr(unsafe.Pointer(b)))
	return b == nil || *b == 0
}

func (e *automation) setValue(value string) {
	p, _ := e.pattern(valuePattern)
	defer p.release()
	b := bstr(value)
	defer freeString.Call(b)
	check(e.visible(editControl) && p.number(5) == 0 && p.call(3, b)) // !CurrentIsReadOnly, SetValue
}

func (e *automation) actionPattern(hwnd, id uintptr) *automation {
	verifyWindow(hwnd)
	check(inJob(uint32(e.number(processID))) && e.onScreen())
	p, hr := e.pattern(id)
	// An unsupported pattern can return S_OK with a null interface.
	if p == nil {
		fmt.Printf("UIA GetCurrentPattern(%d) 无可用接口，HRESULT=0x%08x\n", id, hr)
		panic(stage)
	}
	return p
}

func (p *automation) expandState() int32 {
	var state int32
	checkUIA("get_CurrentExpandCollapseState", p.result(5, uintptr(unsafe.Pointer(&state))))
	return state
}

func (p *automation) expand() {
	checkUIA("Expand", p.result(3)) // IUIAutomationExpandCollapsePattern::Expand
}

func (e *automation) invoke(hwnd uintptr) {
	p := e.actionPattern(hwnd, invokePattern)
	defer p.release()
	checkUIA("Invoke", p.result(3)) // IUIAutomationInvokePattern::Invoke
}

func (e *automation) foreground() int32 {
	p, _ := e.pattern(textPattern)
	defer p.release()
	var r *automation
	if !p.call(7, uintptr(unsafe.Pointer(&r))) { // DocumentRange
		return -1
	}
	defer r.release()
	var color variant
	defer clearVariant.Call(uintptr(unsafe.Pointer(&color)))
	if !r.call(9, 40008, uintptr(unsafe.Pointer(&color))) || color.kind != 3 { // UIA_ForegroundColorAttributeId, VT_I4
		return -1
	}
	return int32(color.value)
}
