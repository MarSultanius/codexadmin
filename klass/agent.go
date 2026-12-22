package main

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	u32 = windows.NewLazySystemDLL("user32.dll")
	g32 = windows.NewLazySystemDLL("gdi32.dll")
	k32 = windows.NewLazySystemDLL("kernel32.dll")
)

func call(d *windows.LazyDLL, name string, a ...uintptr) uintptr {
	r, _, _ := d.NewProc(name).Call(a...)
	return r
}
func u16(s string) uintptr {
	p, _ := windows.UTF16PtrFromString(strings.ReplaceAll(s, "\x00", ""))
	return uintptr(unsafe.Pointer(p))
}
func metric(i int) int { return int(int32(call(u32, "GetSystemMetrics", uintptr(i)))) }

const (
	magicInput  = 0x4B4C4153 // метка нашего ввода: всё остальное при блокировке отбрасывается
	magicProbe  = 0x4B4C4150
	controlTime = 120 * time.Second
	wmBlock     = 0x8000 + 1
	wmOverlay   = 0x8000 + 2
)

type rect struct{ L, T, R, B int32 }
type point struct{ X, Y int32 }

type agentProc struct {
	mu        sync.Mutex
	out       *link
	ui        AgentUI
	note      string
	noteUntil time.Time
	hand      bool
	control   string
	ctlUntil  time.Time
	attText   string
	attUntil  time.Time
	lastPing  time.Time
	down      map[string]Input // что учитель держит нажатым
	bar, over uintptr
	hooks     [2]uintptr
	scale     int
	blocking  atomic.Bool
	probed    atomic.Int64
	held      [256]bool // нажатое учеником до блокировки: отпускание пропускаем
}

var ag = &agentProc{down: map[string]Input{}}

func runAgent() {
	call(u32, "SetProcessDpiAwarenessContext", ^uintptr(3)) // PER_MONITOR_AWARE_V2
	ag.out = &link{r: os.Stdin, w: os.Stdout}
	ag.lastPing = time.Now()
	ready := make(chan struct{})
	go ag.gui(ready)
	<-ready
	go ag.watch()
	for {
		m, _, err := ag.out.recv()
		if err != nil { // служба исчезла: выход снимает перехват ввода и заставку
			os.Exit(0)
		}
		ag.handle(m)
	}
}

func locked() bool {
	d := call(u32, "OpenInputDesktop", 0, 0, 1)
	if d == 0 {
		return true
	}
	defer call(u32, "CloseDesktop", d)
	b := make([]uint16, 64)
	var n uint32
	call(u32, "GetUserObjectInformationW", d, 2, uintptr(unsafe.Pointer(&b[0])), 128, uintptr(unsafe.Pointer(&n)))
	return !strings.EqualFold(windows.UTF16ToString(b), "Default")
}

func (a *agentProc) barVisible() bool { return call(u32, "IsWindowVisible", a.bar) != 0 }

func (a *agentProc) handle(m Msg) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch m.T {
	case "ping":
		a.lastPing = time.Now()
	case "ui":
		if m.UI != nil {
			if a.ui = *m.UI; !a.ui.Lesson {
				a.release()
				a.attention("", 0)
				a.hand = false
			}
		}
	case "note":
		a.note, a.noteUntil = m.Text, time.Now().Add(6*time.Second)
	case "release":
		a.release()
		a.attention("", 0)
	case "frame":
		go func() {
			var b []byte
			if a.barVisible() && !locked() {
				b = capture(m.Width)
			}
			a.out.raw('F', b)
		}()
	case "input":
		if a.control != "" && !locked() {
			for _, i := range m.Input {
				a.inject(i)
			}
		}
	case "cmd":
		go func(c Cmd) {
			r := a.exec(c)
			r.ID = c.ID
			a.out.send(Msg{T: "ack", Ack: &r})
		}(*m.Cmd)
	}
}

func (a *agentProc) exec(c Cmd) Ack {
	ok := Ack{Status: stApplied}
	rej := func(s string) Ack { return Ack{Status: stRejected, Reason: s} }
	switch c.Type {
	case "message":
		go call(u32, "MessageBoxW", 0, u16(c.Args["text"]), u16("Сообщение преподавателя"), 0x40000|0x40) // TOPMOST|ICONINFORMATION
	case "handDown":
		a.mu.Lock()
		a.hand = false
		a.mu.Unlock()
	case "attentionOff":
		a.mu.Lock()
		a.attention("", 0)
		a.mu.Unlock()
	case "attention":
		sec, _ := strconv.Atoi(c.Args["sec"])
		if sec != 30 && sec != 60 && sec != 180 {
			return rej("неверная длительность")
		}
		a.mu.Lock()
		a.release()
		a.attention(c.Args["text"], time.Duration(sec)*time.Second)
		a.mu.Unlock()
		if !a.probe() {
			return Ack{Status: stPartial, Reason: "заставка показана, ввод не приостановлен"}
		}
	case "control":
		return a.takeControl(c.Args["mode"])
	case "closePids":
		return closePids(c.Args["pids"])
	default:
		return rej("неизвестная команда")
	}
	return ok
}

func (a *agentProc) takeControl(mode string) Ack {
	rej := func(s string) Ack { return Ack{Status: stRejected, Reason: s} }
	if mode == "" {
		a.mu.Lock()
		a.release()
		a.mu.Unlock()
		return Ack{Status: stApplied}
	}
	a.mu.Lock()
	switch {
	case locked():
		a.mu.Unlock()
		return rej("открыт защищённый экран Windows")
	case time.Now().Before(a.attUntil):
		a.mu.Unlock()
		return rej("сначала уберите заставку «Внимание»")
	case mode == "exclusive" && metric(95) > 0: // SM_MAXIMUMTOUCHES
		a.mu.Unlock()
		return rej("есть сенсорный экран: его блокировка не гарантируется. Доступна совместная помощь")
	case a.control == mode: // продление
		a.ctlUntil = time.Now().Add(controlTime)
		a.mu.Unlock()
		return Ack{Status: stApplied}
	}
	a.release()
	a.note, a.noteUntil = "Учитель берёт управление", time.Now().Add(2*time.Second)
	a.mu.Unlock()
	call(u32, "InvalidateRect", a.bar, 0, 1)
	time.Sleep(700 * time.Millisecond) // сначала ученик видит уведомление
	if mode == "exclusive" {
		a.setBlock(true)
		if !a.probe() {
			a.setBlock(false)
			return rej("Windows не подтвердила блокировку ввода ученика. Доступен просмотр")
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Since(a.lastPing) > 3*time.Second || !a.ui.Lesson {
		a.setBlock(false)
		return rej("связь прервалась")
	}
	a.control, a.ctlUntil = mode, time.Now().Add(controlTime)
	return Ack{Status: stApplied}
}

// release возвращает ввод ученику. Под a.mu.
func (a *agentProc) release() {
	for _, i := range a.down {
		i.Down = false
		if i.K == "down" {
			i.K = "up"
		}
		a.send(i)
	}
	a.down = map[string]Input{}
	a.control = ""
	if !time.Now().Before(a.attUntil) {
		a.setBlock(false)
	}
}

// attention показывает или убирает заставку. Под a.mu.
func (a *agentProc) attention(text string, d time.Duration) {
	if d == 0 && a.attUntil.IsZero() {
		return
	}
	if d == 0 {
		a.attUntil = time.Time{}
	} else {
		a.attText, a.attUntil = text, time.Now().Add(d)
	}
	a.setBlock(d > 0 || a.control == "exclusive")
	show := uintptr(0)
	if d > 0 {
		show = 1
	}
	call(u32, "PostMessageW", a.over, wmOverlay, show, 0)
}

func (a *agentProc) setBlock(on bool) {
	if a.blocking.Swap(on) == on {
		return
	}
	v := uintptr(0)
	if on {
		v = 1
	}
	call(u32, "PostMessageW", a.bar, wmBlock, v, 0)
}

// probe: пробное событие без метки учителя должно быть перехвачено.
func (a *agentProc) probe() bool {
	for range 5 {
		t := time.Now().UnixNano()
		mouse(0, 0, 0, 1, magicProbe)
		time.Sleep(60 * time.Millisecond)
		if a.probed.Load() >= t {
			return true
		}
	}
	return false
}

// watch — местный возврат ввода, не зависящий от сети.
func (a *agentProc) watch() {
	for i := 0; ; i++ {
		time.Sleep(250 * time.Millisecond)
		lock := locked()
		lost := a.blocking.Load() && !lock && i%4 == 0 && !a.probe()
		a.mu.Lock()
		now := time.Now()
		dead := now.Sub(a.lastPing) > 3*time.Second
		if a.control != "" && (dead || lock || lost || now.After(a.ctlUntil)) {
			a.release()
		}
		if !a.attUntil.IsZero() && (dead || now.After(a.attUntil)) {
			a.attention("", 0)
		}
		if i%2 == 0 {
			s := &AgentInfo{Locked: lock, Bar: a.barVisible(), Control: a.control, Hand: a.hand}
			if a.control != "" {
				s.Left = int(time.Until(a.ctlUntil).Seconds())
			}
			if !lock && a.ui.Lesson {
				s.App = foreground()
			}
			a.mu.Unlock()
			if a.out.send(Msg{T: "agent", Agent: s}) != nil {
				os.Exit(0)
			}
			call(u32, "InvalidateRect", a.bar, 0, 0)
			call(u32, "InvalidateRect", a.over, 0, 0)
			continue
		}
		a.mu.Unlock()
	}
}

// ---- ввод ----

type winInput struct {
	Type uint32
	_    uint32
	Data [4]uint64
}

func sendInput(in winInput) {
	call(u32, "SendInput", 1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func mouse(dx, dy, data, flags uint32, extra uint64) {
	sendInput(winInput{Type: 0, Data: [4]uint64{uint64(dx) | uint64(dy)<<32, uint64(data) | uint64(flags)<<32, 0, extra}})
}

func key(vk, scan uint16, flags uint32) {
	sendInput(winInput{Type: 1, Data: [4]uint64{uint64(vk) | uint64(scan)<<16 | uint64(flags)<<32, 0, magicInput}})
}

func (a *agentProc) inject(i Input) { // под a.mu
	id := fmt.Sprint(i.K == "key", i.B, i.VK)
	switch {
	case i.K == "down" || (i.K == "key" && i.Down):
		a.down[id] = i
	case i.K == "up":
		delete(a.down, fmt.Sprint(false, i.B, i.VK))
	case i.K == "key":
		delete(a.down, id)
	}
	a.send(i)
}

func (a *agentProc) send(i Input) {
	switch i.K {
	case "move", "down", "up":
		n := func(v float64) uint32 { return uint32(min(max(v, 0), 1) * 65535) }
		f := uint32(0x8000 | 1)
		if i.K != "move" {
			btn := map[int][2]uint32{0: {2, 4}, 1: {0x20, 0x40}, 2: {8, 0x10}}[i.B]
			if i.K == "down" {
				f |= btn[0]
			} else {
				f |= btn[1]
			}
		}
		mouse(n(i.X), n(i.Y), 0, f, magicInput)
	case "wheel":
		mouse(0, 0, uint32(int32(i.Y)), 0x800, magicInput)
	case "key":
		if i.VK < 1 || i.VK > 254 {
			return
		}
		f := uint32(0)
		if slices.Contains([]int{33, 34, 35, 36, 37, 38, 39, 40, 45, 46, 91, 92}, i.VK) {
			f = 1 // EXTENDEDKEY
		}
		if !i.Down {
			f |= 2
		}
		key(uint16(i.VK), 0, f)
	case "char": // Unicode: не зависит от раскладки ученика
		for _, c := range utf16.Encode([]rune(clip(i.S, 16))) {
			key(0, c, 4)
			key(0, c, 4|2)
		}
	}
}

func mouseHook(code, w uintptr, l unsafe.Pointer) uintptr {
	if int32(code) >= 0 && ag.blocking.Load() {
		h := (*struct {
			Pt                point
			Data, Flags, Time uint32
			Extra             uintptr
		})(l)
		if h.Extra == magicProbe {
			ag.probed.Store(time.Now().UnixNano())
			return 1
		}
		vk := map[uintptr]int{0x202: 1, 0x205: 2, 0x208: 4}[w]
		if h.Extra != magicInput && !(vk != 0 && ag.letUp(vk)) {
			return 1
		}
	}
	return call(u32, "CallNextHookEx", 0, code, w, uintptr(l))
}

func keyHook(code, w uintptr, l unsafe.Pointer) uintptr {
	if int32(code) >= 0 && ag.blocking.Load() {
		h := (*struct {
			VK, Scan, Flags, Time uint32
			Extra                 uintptr
		})(l)
		if h.Extra != magicInput && !(h.Flags&0x80 != 0 && ag.letUp(int(h.VK&255))) {
			return 1
		}
	}
	return call(u32, "CallNextHookEx", 0, code, w, uintptr(l))
}

// letUp один раз пропускает отпускание того, что было зажато до блокировки. Поток окна.
func (a *agentProc) letUp(vk int) bool {
	ok := a.held[vk]
	a.held[vk] = false
	return ok
}

// ---- окна ----

func (a *agentProc) gui(ready chan struct{}) {
	runtime.LockOSThread()
	inst := call(k32, "GetModuleHandleW", 0)
	name := u16("KlassAgent")
	wc := struct {
		Size, Style              uint32
		Proc                     uintptr
		Extra, WndExtra          int32
		Inst, Icon, Cursor, Back uintptr
		Menu, Class, IconSm      uintptr
	}{Proc: windows.NewCallback(wndProc), Inst: inst, Class: name, Cursor: call(u32, "LoadCursorW", 0, 32512)}
	wc.Size = uint32(unsafe.Sizeof(wc))
	call(u32, "RegisterClassExW", uintptr(unsafe.Pointer(&wc)))
	a.scale = int(call(u32, "GetDpiForSystem"))
	const ex = 0x8 | 0x80 | 0x08000000 // TOPMOST | TOOLWINDOW | NOACTIVATE
	mk := func(title string) uintptr {
		return call(u32, "CreateWindowExW", ex, name, u16(title), 0x80000000, 0, 0, 10, 10, 0, 0, inst, 0)
	}
	a.bar, a.over = mk("Класс: статус урока"), mk("Внимание на преподавателя")
	a.place()
	call(u32, "ShowWindow", a.bar, 8)
	close(ready)
	mouseCB, keyCB := windows.NewCallback(mouseHook), windows.NewCallback(keyHook)
	var m struct {
		Hwnd    uintptr
		Msg     uint32
		W, L    uintptr
		Time    uint32
		Pt      point
		Private uint32
	}
	for int32(call(u32, "GetMessageW", uintptr(unsafe.Pointer(&m)), 0, 0, 0)) > 0 {
		if m.Msg == wmBlock {
			for i, h := range a.hooks {
				if h != 0 {
					call(u32, "UnhookWindowsHookEx", h)
				}
				a.hooks[i] = 0
			}
			if m.W == 1 {
				for vk := range a.held {
					a.held[vk] = call(u32, "GetAsyncKeyState", uintptr(vk))&0x8000 != 0
				}
				a.hooks = [2]uintptr{call(u32, "SetWindowsHookExW", 14, mouseCB, inst, 0), call(u32, "SetWindowsHookExW", 13, keyCB, inst, 0)}
			}
			continue
		}
		call(u32, "TranslateMessage", uintptr(unsafe.Pointer(&m)))
		call(u32, "DispatchMessageW", uintptr(unsafe.Pointer(&m)))
	}
	os.Exit(1)
}

func (a *agentProc) px(n int) int { return n * a.scale / 96 }

func (a *agentProc) place() {
	var r rect
	call(u32, "SystemParametersInfoW", 0x30, 0, uintptr(unsafe.Pointer(&r)), 0)
	w, h := a.px(640), a.px(34)
	x := (int(r.L) + int(r.R) - w) / 2
	call(u32, "SetWindowPos", a.bar, ^uintptr(0), uintptr(x), uintptr(int(r.B)-h), uintptr(w), uintptr(h), 0x10)
}

func (a *agentProc) barText() (text, button string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Now().Before(a.noteUntil) {
		return a.note, ""
	}
	if !a.ui.Lesson {
		return "Класс: урока нет, экран закрыт для просмотра", ""
	}
	who := "экран сейчас не смотрят"
	switch {
	case a.control == "exclusive":
		who = "управляет учитель"
	case a.control == "help":
		who = "учитель помогает"
	case a.ui.Viewing:
		who = "учитель видит экран"
	}
	button = "Нужна помощь"
	if a.hand {
		button = "Отменить просьбу"
	}
	return fmt.Sprintf("%s до %s · %s", a.ui.Profile, time.UnixMilli(a.ui.Ends).Format("15:04"), who), button
}

func wndProc(h, msg, w, l uintptr) uintptr {
	a := ag
	switch msg {
	case 0x0F: // WM_PAINT
		var ps [128]byte
		dc := call(u32, "BeginPaint", h, uintptr(unsafe.Pointer(&ps[0])))
		var r rect
		call(u32, "GetClientRect", h, uintptr(unsafe.Pointer(&r)))
		if h == a.over {
			a.mu.Lock()
			t, left := a.attText, int(time.Until(a.attUntil).Seconds())+1
			a.mu.Unlock()
			if t == "" {
				t = "Внимание на преподавателя"
			}
			a.draw(dc, r, 0x2A3A1D, t+"\n\n"+fmt.Sprintf("%d:%02d", max(left, 0)/60, max(left, 0)%60), 44, true)
		} else {
			t, b := a.barText()
			left := r
			if b != "" {
				left.R -= int32(a.px(170))
				right := r
				right.L = left.R
				a.draw(dc, right, 0x4A5A1C, b, 15, false)
			}
			a.draw(dc, left, 0x262A1D, t, 15, false)
		}
		call(u32, "EndPaint", h, uintptr(unsafe.Pointer(&ps[0])))
		return 0
	case 0x14: // WM_ERASEBKGND
		return 1
	case 0x21: // WM_MOUSEACTIVATE
		return 3
	case 0x202: // WM_LBUTTONUP
		if h == a.bar && int(int16(l)) > a.px(640-170) {
			a.mu.Lock()
			if a.ui.Lesson && !time.Now().Before(a.noteUntil) {
				a.hand = !a.hand
			}
			a.mu.Unlock()
			call(u32, "InvalidateRect", h, 0, 0)
		}
		return 0
	case 0x10: // WM_CLOSE: индикатор не закрывается
		return 0
	case 0x7E, 0x1A: // смена разрешения или рабочей области
		if h == a.bar {
			a.place()
		}
	case wmOverlay:
		if w == 1 {
			call(u32, "SetWindowPos", h, ^uintptr(0), uintptr(metric(76)), uintptr(metric(77)), uintptr(metric(78)), uintptr(metric(79)), 0x10|0x40)
		} else {
			call(u32, "ShowWindow", h, 0)
		}
		return 0
	}
	return call(u32, "DefWindowProcW", h, msg, w, l)
}

func (a *agentProc) draw(dc uintptr, r rect, color uintptr, text string, size int, multi bool) {
	br := call(g32, "CreateSolidBrush", color)
	call(u32, "FillRect", dc, uintptr(unsafe.Pointer(&r)), br)
	call(g32, "DeleteObject", br)
	f := call(g32, "CreateFontW", uintptr(-a.px(size)), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, 5, 0, u16("Segoe UI"))
	old := call(g32, "SelectObject", dc, f)
	call(g32, "SetBkMode", dc, 1)
	call(g32, "SetTextColor", dc, 0xFFFFFF)
	flags := uintptr(0x1 | 0x4 | 0x20 | 0x8000 | 0x800) // центр, одна строка, многоточие
	if multi {
		flags = 0x1 | 0x10 | 0x800
		h := r.B - r.T
		r.T += h / 3
		r.L, r.R = r.L+int32(a.px(60)), r.R-int32(a.px(60))
	}
	call(u32, "DrawTextW", dc, u16(text), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags)
	call(g32, "SelectObject", dc, old)
	call(g32, "DeleteObject", f)
}

// ---- экран ----

// shortcut: снимается только основной монитор; выбор монитора добавить, если на местах есть вторые экраны.
func capture(width int) []byte {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	sw, sh := metric(0), metric(1)
	if sw == 0 || sh == 0 {
		return nil
	}
	w := min(width, sw)
	h := sh * w / sw
	scr := call(u32, "GetDC", 0)
	defer call(u32, "ReleaseDC", 0, scr)
	dc := call(g32, "CreateCompatibleDC", scr)
	defer call(g32, "DeleteDC", dc)
	bi := struct {
		Size         uint32
		W, H         int32
		Planes, Bits uint16
		Compression  uint32
		Rest         [6]uint32
	}{40, int32(w), int32(-h), 1, 32, 0, [6]uint32{}}
	var bits unsafe.Pointer
	bmp := call(g32, "CreateDIBSection", scr, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 {
		return nil
	}
	defer call(g32, "DeleteObject", bmp)
	old := call(g32, "SelectObject", dc, bmp)
	defer call(g32, "SelectObject", dc, old)
	call(g32, "SetStretchBltMode", dc, 4)
	if call(g32, "StretchBlt", dc, 0, 0, uintptr(w), uintptr(h), scr, 0, 0, uintptr(sw), uintptr(sh), 0xCC0020) == 0 {
		return nil
	}
	ci := struct {
		Size, Flags uint32
		Cursor      uintptr
		Pt          point
	}{Size: 24}
	if call(u32, "GetCursorInfo", uintptr(unsafe.Pointer(&ci))) != 0 && ci.Flags == 1 {
		call(u32, "DrawIconEx", dc, uintptr(int(ci.Pt.X)*w/sw), uintptr(int(ci.Pt.Y)*h/sh), ci.Cursor, 0, 0, 0, 0, 3)
	}
	call(g32, "GdiFlush")
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	src := unsafe.Slice((*byte)(bits), w*h*4)
	for i := 0; i < len(src); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = src[i+2], src[i+1], src[i], 255
	}
	q := 70
	if width <= 480 {
		q = 50
	}
	var b bytes.Buffer
	if jpeg.Encode(&b, img, &jpeg.Options{Quality: q}) != nil {
		return nil
	}
	return b.Bytes()
}

// ---- программы ----

func className(h uintptr) string {
	b := make([]uint16, 128)
	call(u32, "GetClassNameW", h, uintptr(unsafe.Pointer(&b[0])), 128)
	return windows.UTF16ToString(b)
}

func winPid(h uintptr) (p uint32) {
	call(u32, "GetWindowThreadProcessId", h, uintptr(unsafe.Pointer(&p)))
	return
}

var enumMu sync.Mutex
var enumOut []uintptr
var enumCB = windows.NewCallback(func(h, _ uintptr) uintptr { enumOut = append(enumOut, h); return 1 })

func enum(parent uintptr) []uintptr {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumOut = nil
	if parent == 0 {
		call(u32, "EnumWindows", enumCB, 0)
	} else {
		call(u32, "EnumChildWindows", parent, enumCB, 0)
	}
	return enumOut
}

// ownerPid: окно упакованного приложения рисует ApplicationFrameHost, настоящий процесс — в дочернем окне.
func ownerPid(h uintptr) uint32 {
	p := winPid(h)
	if className(h) == "ApplicationFrameWindow" {
		for _, c := range enum(h) {
			if q := winPid(c); q != p {
				return q
			}
		}
	}
	return p
}

func appWindows(pids []string) (out []uintptr) {
	for _, h := range enum(0) {
		if call(u32, "IsWindowVisible", h) != 0 && call(u32, "GetWindow", h, 4) == 0 && slices.Contains(pids, strconv.Itoa(int(ownerPid(h)))) {
			out = append(out, h)
		}
	}
	return
}

func closePids(list string) Ack {
	pids := strings.Split(list, ",")
	for _, h := range appWindows(pids) {
		if call(u32, "IsWindowEnabled", h) != 0 { // отключено — программа уже спрашивает о сохранении
			call(u32, "PostMessageW", h, 0x10, 0, 0)
		}
	}
	for range 15 {
		time.Sleep(200 * time.Millisecond)
		if len(appWindows(pids)) == 0 {
			return Ack{Status: stApplied}
		}
	}
	return Ack{Status: stPartial, Reason: "программа не закрылась: возможно, спрашивает о сохранении"}
}

func foreground() string {
	h := call(u32, "GetForegroundWindow")
	if h == 0 {
		return ""
	}
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, ownerPid(h))
	if err != nil {
		return "Системное окно"
	}
	defer windows.CloseHandle(p)
	b := make([]uint16, 1024)
	n := uint32(len(b))
	if windows.QueryFullProcessImageName(p, 0, &b[0], &n) != nil {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(windows.UTF16ToString(b)), ".exe")
}
