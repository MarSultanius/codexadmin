package main

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"klass/slices"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	u32 = windows.NewLazySystemDLL("user32.dll")
	g32 = windows.NewLazySystemDLL("gdi32.dll")
	k32 = windows.NewLazySystemDLL("kernel32.dll")
)

var procs sync.Map

// call возвращает 0, если функции нет: Windows 7 не знает части новых вызовов.
func call(d *windows.LazyDLL, name string, a ...uintptr) uintptr {
	v, ok := procs.Load(d.Name + name)
	if !ok {
		p := d.NewProc(name)
		if p.Find() != nil {
			p = nil
		}
		v, _ = procs.LoadOrStore(d.Name+name, p)
	}
	p := v.(*windows.LazyProc)
	if p == nil {
		return 0
	}
	r, _, _ := p.Call(a...)
	return r
}
func u16(s string) uintptr {
	p, _ := windows.UTF16PtrFromString(strings.ReplaceAll(s, "\x00", ""))
	return uintptr(unsafe.Pointer(p))
}
func metric(i int) int { return int(int32(call(u32, "GetSystemMetrics", uintptr(i)))) }

const (
	magicInput = 0x4B4C4153 // метка нашего ввода: всё остальное при блокировке отбрасывается
	magicProbe = 0x4B4C4150
	wmBlock    = 0x8000 + 1
	wmOverlay  = 0x8000 + 2
	wmDemo     = 0x8000 + 3
	wmPoll     = 0x8000 + 4
)

type rect struct{ L, T, R, B int32 }
type point struct{ X, Y int32 }

type agentProc struct {
	mu              sync.Mutex
	out             *link
	ui              AgentUI
	note            string
	noteUntil       time.Time
	need            string
	site            string // последний закрытый сайт: его можно попросить открыть
	mon             int
	volOld          [2]int
	volSaved        bool
	proxyOn         bool
	demo            demoView
	demoMode        string
	clip            uintptr
	control         string
	attText         string
	attUntil        time.Time
	lastPing        time.Time
	down            map[string]Input // что учитель держит нажатым
	bar, over, show uintptr
	ask             uintptr // окно опроса
	poll            pollView
	snd             player
	usb             []string
	hooks           [2]uintptr
	scale           int
	blocking        atomic.Bool
	probed          atomic.Int64
	volCache        [3]int
	held            [256]bool // нажатое учеником до блокировки: отпускание пропускаем
	sharp           sharpFrames
}

var ag = &agentProc{down: map[string]Input{}}

func dpiAware() {
	if call(u32, "SetProcessDpiAwarenessContext", ^uintptr(3)) == 0 { // PER_MONITOR_AWARE_V2
		call(u32, "SetProcessDPIAware")
	}
}

func runAgent() {
	dpiAware()
	ag.out = &link{r: os.Stdin, w: os.Stdout}
	ag.lastPing = time.Now()
	ready := make(chan struct{})
	go ag.gui(ready)
	<-ready
	go ag.watch()
	for {
		m, jpg, err := ag.out.recv()
		if err != nil { // служба исчезла: выход снимает перехват ввода и заставку
			os.Exit(0)
		}
		if jpg != nil {
			ag.demoFrame(jpg)
			continue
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

// say показывает сообщение на полоске. Под a.mu.
func (a *agentProc) say(text string, sec int) {
	a.note, a.noteUntil = text, time.Now().Add(time.Duration(sec)*time.Second)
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
			if a.ui.Proxy != m.UI.Proxy { // не ждём очередной проверки
				go func() {
					a.mu.Lock()
					a.syncProxy(0)
					a.mu.Unlock()
				}()
			}
			if a.ui = *m.UI; !a.ui.Lesson {
				a.release()
				a.attention("", 0)
				a.demoOff()
				a.need, a.site, a.poll = "", "", pollView{}
				a.hidePoll()
				if a.volSaved {
					a.volSaved = false
					go setVolume(a.volOld[0], a.volOld[1] == 1)
				}
			}
		}
	case "note":
		a.say(m.Text, 6)
	case "snd":
		if a.demoMode != "" {
			go a.snd.push(m.Width, m.Data)
		}
	case "blocked":
		a.site = m.Text
	case "demo":
		if m.Text == "off" {
			a.demoOff()
		} else if a.ui.Lesson {
			if a.demoMode != "" && a.demoMode != m.Text {
				a.demoOff()
			}
			a.demoMode = m.Text
		}
	case "release":
		a.release()
		a.attention("", 0)
		a.demoOff()
	case "frame":
		if m.Width > 640 {
			a.mon = m.Mon
		}
		go func() {
			var b []byte
			if !locked() {
				if m.Sharp {
					b = a.sharp.encode(snap(m.Width, monitor(m.Mon), 0, nil))
				} else {
					b = capture(m.Width, m.Mon)
				}
			}
			a.out.raw('F', b)
		}()
	case "input":
		if a.control != "" && !locked() {
			for _, i := range m.Input {
				if i.K == "lang" {
					cycleLayout(call(u32, "GetForegroundWindow"))
					continue
				}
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
		a.need = ""
		a.mu.Unlock()
	case "filePut", "fileList", "fileGet":
		return agentFile(c)
	case "poll":
		return a.showPoll(c.Args)
	case "pollOff":
		a.hidePoll()
	case "volume":
		return a.volume(c.Args["level"])
	case "launch":
		return launch(c.Args["name"])
	case "openURL":
		if u := c.Args["url"]; !strings.HasPrefix(u, "https://") || call(windows.NewLazySystemDLL("shell32.dll"), "ShellExecuteW", 0, u16("open"), u16(u), 0, 0, 1) <= 32 {
			return rej("браузер не открылся")
		}
	case "lock":
		if call(u32, "LockWorkStation") == 0 {
			return rej("Windows не заблокировала экран")
		}
	case "sleep":
		go func() {
			time.Sleep(time.Second)
			call(windows.NewLazySystemDLL("powrprof.dll"), "SetSuspendState", 0, 0, 0)
		}()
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
		return rej("у ученика открыт экран входа, Ctrl+Alt+Del или запрос администратора. Когда он закроется, нажмите ещё раз")
	case time.Now().Before(a.attUntil):
		a.mu.Unlock()
		return rej("сначала уберите заставку «Внимание»")
	case mode == "exclusive" && metric(95) > 0: // SM_MAXIMUMTOUCHES
		a.mu.Unlock()
		return rej("сенсорный экран не выключился. Доступна совместная помощь")
	case a.control == mode:
		a.mu.Unlock()
		return Ack{Status: stApplied}
	}
	a.release()
	a.mu.Unlock()
	if mode == "exclusive" {
		a.setBlock(true)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Since(a.lastPing) > 3*time.Second || !a.ui.Lesson {
		a.setBlock(false)
		return rej("связь прервалась")
	}
	a.control = mode
	return Ack{Status: stApplied}
}

// letGo отпускает всё, что преподаватель держит нажатым. Под a.mu.
func (a *agentProc) letGo() {
	for _, i := range a.down {
		i.Down = false
		if i.K == "down" {
			i.K = "up"
		}
		a.send(i)
	}
	a.down = map[string]Input{}
}

// release возвращает ввод ученику. Под a.mu.
func (a *agentProc) release() {
	a.letGo()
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
	for i := 0; i < 5; i++ {
		t := time.Now().UnixNano()
		mouse(0, 0, 0, 1, magicProbe)
		time.Sleep(60 * time.Millisecond)
		if a.probed.Load() >= t {
			return true
		}
	}
	return false
}

// watch — местный возврат ввода, не зависящий от сети: пропал пульс преподавателя — ученик снова управляет сам.
func (a *agentProc) watch() {
	go func() { // опрос флешки бывает долгим и не должен задерживать возврат ввода
		for ; ; time.Sleep(2 * time.Second) {
			a.mu.Lock()
			on := a.ui.NoUSB
			a.mu.Unlock()
			var d []string
			if on {
				d = openDrives()
			}
			a.mu.Lock()
			a.usb = d
			a.mu.Unlock()
		}
	}()
	wasLocked := false
	for i := 0; ; i++ {
		time.Sleep(250 * time.Millisecond)
		lock := locked()
		a.mu.Lock()
		now := time.Now()
		dead := now.Sub(a.lastPing) > 3*time.Second
		if a.control != "" && dead {
			a.release()
		} else if a.control != "" && wasLocked && !lock { // ученик вернулся с экрана Ctrl+Alt+Del: управление остаётся у преподавателя
			a.letGo()
			if a.control == "exclusive" {
				a.blocking.Store(false)
				a.setBlock(true)
			}
		}
		wasLocked = lock
		if a.demo.mode != "" && now.Sub(a.demo.at) > 4*time.Second {
			a.demoOff()
		}
		if a.ui.Lesson && a.ui.NoClip {
			if n := call(u32, "GetClipboardSequenceNumber"); n != a.clip {
				clearClipboard()
				a.clip = call(u32, "GetClipboardSequenceNumber")
			}
		}
		if !a.attUntil.IsZero() && (dead || now.After(a.attUntil)) {
			a.attention("", 0)
		}
		if i%2 == 0 {
			s := &AgentInfo{Locked: lock, Bar: a.barVisible(), Control: a.control, Need: a.need, Mons: len(monitors()), Proxy: a.syncProxy(i), Vol: -1, USB: a.usb, Touch: metric(95) > 0, Vote: a.poll.vote}
			if a.poll.vote > 0 {
				s.Poll = a.poll.id
			}
			if i%8 == 0 || a.volCache[0] == 0 {
				if v, m, err := getVolume(); err == nil {
					a.volCache = [3]int{1, v, 0}
					if m {
						a.volCache[2] = 1
					}
				} else {
					a.volCache = [3]int{1, -1, 0}
				}
			}
			s.Vol, s.Muted = a.volCache[1], a.volCache[2] == 1
			if !lock && a.ui.Lesson {
				s.App, s.Wins = foreground(), windowList()
			}
			a.mu.Unlock()
			if a.out.send(Msg{T: "agent", Agent: s}) != nil {
				os.Exit(0)
			}
			call(u32, "InvalidateRect", a.bar, 0, 0)
			call(u32, "InvalidateRect", a.over, 0, 0)
			if i%40 == 0 { // другое окно поверх всех могло закрыть индикатор
				call(u32, "SetWindowPos", a.bar, ^uintptr(0), 0, 0, 0, 0, 0x13)
			}
			continue
		}
		a.mu.Unlock()
	}
}

// ---- ввод ----

// Раскладка полей совпадает с INPUT и в 32-, и в 64-битной программе.
type mouseInput struct {
	Type uint32
	M    struct {
		DX, DY, Data, Flags, Time uint32
		Extra                     uintptr
	}
}
type keyInput struct {
	Type uint32
	K    struct {
		VK, Scan    uint16
		Flags, Time uint32
		Extra       uintptr
		_           [8]byte
	}
}

func mouse(dx, dy, data, flags uint32, extra uintptr) {
	var in mouseInput
	in.M.DX, in.M.DY, in.M.Data, in.M.Flags, in.M.Extra = dx, dy, data, flags, extra
	call(u32, "SendInput", 1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func key(vk, scan uint16, flags uint32) {
	in := keyInput{Type: 1}
	in.K.VK, in.K.Scan, in.K.Flags, in.K.Extra = vk, scan, flags, magicInput
	call(u32, "SendInput", 1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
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
		// Доля экрана → доля всего рабочего стола из нескольких мониторов.
		m := monitor(a.mon)
		n := func(v float64, from, to int32, start, size int) uint32 {
			v = math.Min(math.Max(v, 0), 1)
			return uint32((float64(from) + v*float64(to-from-1) - float64(start)) * 65535 / math.Max(float64(size-1), 1))
		}
		x, y := n(i.X, m.L, m.R, metric(76), metric(78)), n(i.Y, m.T, m.B, metric(77), metric(79))
		f := uint32(0x8000 | 0x4000 | 1)
		if i.K != "move" {
			btn := map[int][2]uint32{0: {2, 4}, 1: {0x20, 0x40}, 2: {8, 0x10}}[i.B]
			if i.K == "down" {
				f |= btn[0]
			} else {
				f |= btn[1]
			}
		}
		mouse(x, y, 0, f, magicInput)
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
		key(uint16(i.VK), uint16(call(u32, "MapVirtualKeyW", uintptr(i.VK), 0)), f) // VS Code узнаёт сочетания по скан-коду
	case "char": // Unicode: не зависит от раскладки ученика
		for _, c := range utf16.Encode([]rune(clip(i.S, 16))) {
			key(0, c, 4)
			key(0, c, 4|2)
		}
	}
}

// cycleLayout переключает окно ученика на следующую раскладку — как Alt+Shift у преподавателя.
func cycleLayout(win uintptr) {
	var all [32]uintptr
	n := call(u32, "GetKeyboardLayoutList", uintptr(len(all)), uintptr(unsafe.Pointer(&all[0])))
	if n < 2 {
		return
	}
	cur := call(u32, "GetKeyboardLayout", call(u32, "GetWindowThreadProcessId", win, 0))
	i := 0
	for j := uintptr(0); j < n; j++ {
		if all[j] == cur {
			i = int(j)
		}
	}
	call(u32, "PostMessageW", win, 0x50, 0, all[(i+1)%int(n)]) // WM_INPUTLANGCHANGEREQUEST
}

// setLang переводит окно ученика на язык клавиатуры преподавателя.
func setLang(win, lang uintptr) {
	if call(u32, "GetKeyboardLayout", call(u32, "GetWindowThreadProcessId", win, 0))&0xFFFF == lang {
		return
	}
	var all [32]uintptr
	n := call(u32, "GetKeyboardLayoutList", uintptr(len(all)), uintptr(unsafe.Pointer(&all[0])))
	hkl := uintptr(0)
	for _, h := range all[:n] {
		if h&0xFFFF == lang {
			hkl = h
			break
		}
	}
	if hkl == 0 { // такого языка на ноутбуке ещё нет
		if hkl = call(u32, "LoadKeyboardLayoutW", u16(fmt.Sprintf("%08X", lang)), 0x80); hkl == 0 {
			return
		}
	}
	call(u32, "PostMessageW", win, 0x50, 0, hkl) // WM_INPUTLANGCHANGEREQUEST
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
	inst, name := call(k32, "GetModuleHandleW", 0), u16("KlassAgent")
	registerClass(name, windows.NewCallback(wndProc))
	a.scale = screenDPI()
	const ex = 0x8 | 0x80 | 0x08000000 // TOPMOST | TOOLWINDOW | NOACTIVATE
	mk := func(title string) uintptr {
		return call(u32, "CreateWindowExW", ex, name, u16(title), 0x80000000, 0, 0, 10, 10, 0, 0, inst, 0)
	}
	a.bar, a.over, a.show = mk("Класс: полоска ученика"), mk("Внимание на преподавателя"), mk("Экран преподавателя")
	a.ask = mk("Вопрос преподавателя")
	a.place()
	close(ready)
	mouseCB, keyCB := windows.NewCallback(mouseHook), windows.NewCallback(keyHook)
	var m winMsg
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

const barW = 400 // ширина полоски внизу экрана

func (a *agentProc) place() {
	var r rect
	call(u32, "SystemParametersInfoW", 0x30, 0, uintptr(unsafe.Pointer(&r)), 0)
	w, h := a.px(barW), a.px(34)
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
		return "Класс: ждём преподавателя", ""
	}
	who := "Экран сейчас не смотрят"
	switch {
	case a.control == "exclusive":
		who = "Управляет учитель"
	case a.control == "help":
		who = "Учитель помогает"
	case a.ui.Viewing:
		who = "Учитель видит экран"
	}
	button = "Позвать учителя"
	if a.need != "" {
		button = "Просьба отправлена"
	}
	return who, button
}

func wndProc(h, msg, w, l uintptr) uintptr {
	a := ag
	switch msg {
	case 0x0F: // WM_PAINT
		var ps [128]byte
		dc := call(u32, "BeginPaint", h, uintptr(unsafe.Pointer(&ps[0])))
		var r rect
		call(u32, "GetClientRect", h, uintptr(unsafe.Pointer(&r)))
		if h == a.show {
			a.paintDemo(dc, r)
		} else if h == a.ask {
			a.paintPoll(dc, r)
		} else if h == a.over {
			a.mu.Lock()
			t, left := a.attText, int(time.Until(a.attUntil).Seconds())+1
			a.mu.Unlock()
			if left < 0 {
				left = 0
			}
			if t == "" {
				t = "Внимание на преподавателя"
			}
			a.draw(dc, r, 0x2A3A1D, t+"\n\n"+fmt.Sprintf("%d:%02d", left/60, left%60), 44, true)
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
		if h == a.bar && int(int16(l)) > a.px(barW-170) {
			a.menu()
			call(u32, "InvalidateRect", h, 0, 0)
		}
		if h == a.ask {
			a.clickPoll(l)
		}
		return 0
	case 0x10: // WM_CLOSE: индикатор не закрывается
		return 0
	case 0x7E, 0x1A: // смена разрешения или рабочей области
		if h == a.bar {
			a.place()
		}
	case wmPoll:
		a.placePoll(int(w))
		return 0
	case wmDemo:
		switch w {
		case 0:
			call(u32, "ShowWindow", h, 0)
		case 2:
			call(u32, "SetWindowPos", h, ^uintptr(0), 0, 0, uintptr(metric(0)), uintptr(metric(1)), 0x10|0x40)
			call(u32, "SetWindowPos", a.bar, ^uintptr(0), 0, 0, 0, 0, 0x13)
		default:
			W := metric(0) * 6 / 10
			call(u32, "SetWindowPos", h, ^uintptr(0), uintptr(metric(0)-W), 0, uintptr(W), uintptr(W*9/16), 0x10|0x40)
		}
		return 0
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
	fill(dc, r, color)
	flags := uintptr(0x1 | 0x4 | 0x20 | 0x8000 | 0x800) // центр, одна строка, многоточие
	if multi {
		flags = 0x1 | 0x10 | 0x800
		h := r.B - r.T
		r.T += h / 3
		r.L, r.R = r.L+int32(a.px(60)), r.R-int32(a.px(60))
	}
	a.text(dc, r, text, size, flags)
}

func (a *agentProc) text(dc uintptr, r rect, text string, size int, flags uintptr) {
	if text == "" {
		return
	}
	f := call(g32, "CreateFontW", uintptr(-a.px(size)), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, 5, 0, u16("Segoe UI"))
	old := call(g32, "SelectObject", dc, f)
	call(g32, "SetBkMode", dc, 1)
	call(g32, "SetTextColor", dc, 0xFFFFFF)
	call(u32, "DrawTextW", dc, u16(text), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags)
	call(g32, "SelectObject", dc, old)
	call(g32, "DeleteObject", f)
}

// ---- экран ----

var monMu sync.Mutex
var monOut []rect
var monCB = windows.NewCallback(func(_, _ uintptr, r *rect, _ uintptr) uintptr { monOut = append(monOut, *r); return 1 })

// monitors: первым идёт основной экран.
func monitors() []rect {
	monMu.Lock()
	defer monMu.Unlock()
	monOut = nil
	call(u32, "EnumDisplayMonitors", 0, 0, monCB, 0)
	out := []rect{{0, 0, int32(metric(0)), int32(metric(1))}}
	for _, r := range monOut {
		if r.L != 0 || r.T != 0 {
			out = append(out, r)
		}
	}
	return out
}

func monitor(n int) rect {
	ms := monitors()
	if n < 0 || n >= len(ms) {
		n = 0
	}
	return ms[n]
}

func capture(width, mon int) []byte { return grab(width, monitor(mon), 0, nil) }

// grab — снимок в JPEG; качество зависит от назначения кадра.
func grab(width int, m rect, win uintptr, after func(dc uintptr, w, h int)) []byte {
	q := 72
	switch {
	case width <= 480:
		q = 52
	case width >= 1200:
		q = 85
	}
	return jpg(snap(width, m, win, after), q)
}

func jpg(img *image.RGBA, q int) []byte {
	var b bytes.Buffer
	if img == nil || jpeg.Encode(&b, img, &jpeg.Options{Quality: q}) != nil {
		return nil
	}
	return b.Bytes()
}

// sharpFrames: пока экран движется, идёт быстрый JPEG; замер — тот же кадр без потерь.
type sharpFrames struct {
	mu       sync.Mutex
	pix, png []byte
}

func (f *sharpFrames) encode(img *image.RGBA) []byte {
	if img == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !bytes.Equal(img.Pix, f.pix) {
		f.pix, f.png = img.Pix, nil
		return jpg(img, 92)
	}
	if f.png == nil {
		var b bytes.Buffer
		e := png.Encoder{CompressionLevel: png.BestSpeed}
		if e.Encode(&b, img) != nil || b.Len() > 2<<20 { // фотографии без потерь слишком тяжелы для Wi-Fi
			f.png = jpg(img, 95)
		} else {
			f.png = b.Bytes()
		}
	}
	return f.png
}

// snap снимает область m рабочего стола или, если задано win, отдельное окно: даже закрытое другими.
func snap(width int, m rect, win uintptr, after func(dc uintptr, w, h int)) *image.RGBA {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	sw, sh := int(m.R-m.L), int(m.B-m.T)
	if sw <= 0 || sh <= 0 {
		return nil
	}
	w := width
	if w > sw {
		w = sw
	}
	h := sh * w / sw
	scr := call(u32, "GetDC", 0)
	defer call(u32, "ReleaseDC", 0, scr)
	dc := call(g32, "CreateCompatibleDC", scr)
	defer call(g32, "DeleteDC", dc)
	bi := bmpHeader(w, h)
	var bits unsafe.Pointer
	bmp := call(g32, "CreateDIBSection", scr, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 {
		return nil
	}
	defer call(g32, "DeleteObject", bmp)
	old := call(g32, "SelectObject", dc, bmp)
	defer call(g32, "SelectObject", dc, old)
	call(g32, "SetStretchBltMode", dc, 4)
	from, x, y := scr, int(m.L), int(m.T)
	if win != 0 {
		var wr rect
		call(u32, "GetWindowRect", win, uintptr(unsafe.Pointer(&wr)))
		ww, wh := uintptr(wr.R-wr.L), uintptr(wr.B-wr.T)
		if ww == 0 || wh == 0 || ww > 16000 || wh > 16000 {
			return nil
		}
		from = call(g32, "CreateCompatibleDC", scr)
		defer call(g32, "DeleteDC", from)
		wb := call(g32, "CreateCompatibleBitmap", scr, ww, wh)
		defer call(g32, "DeleteObject", wb)
		defer call(g32, "SelectObject", from, call(g32, "SelectObject", from, wb))
		if call(u32, "PrintWindow", win, from, 2) == 0 && call(u32, "PrintWindow", win, from, 0) == 0 { // Windows 7 не знает флага 2
			return nil
		}
		x, y = int(m.L-wr.L), int(m.T-wr.T)
	}
	if call(g32, "StretchBlt", dc, 0, 0, uintptr(w), uintptr(h), from, uintptr(x), uintptr(y), uintptr(sw), uintptr(sh), 0xCC0020) == 0 {
		return nil
	}
	ci := struct {
		Size, Flags uint32
		Cursor      uintptr
		Pt          point
	}{}
	ci.Size = uint32(unsafe.Sizeof(ci))
	if call(u32, "GetCursorInfo", uintptr(unsafe.Pointer(&ci))) != 0 && ci.Flags == 1 {
		call(u32, "DrawIconEx", dc, uintptr(int(ci.Pt.X-m.L)*w/sw), uintptr(int(ci.Pt.Y-m.T)*h/sh), ci.Cursor, 0, 0, 0, 0, 3)
	}
	if after != nil {
		after(dc, w, h)
	}
	call(g32, "GdiFlush")
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	src := unsafe.Slice((*byte)(bits), w*h*4)
	for i := 0; i < len(src); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = src[i+2], src[i+1], src[i], 255
	}
	return img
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
	for i := 0; i < 15; i++ {
		time.Sleep(200 * time.Millisecond)
		if len(appWindows(pids)) == 0 {
			return Ack{Status: stApplied}
		}
	}
	return Ack{Status: stPartial, Reason: "программа не закрылась: возможно, спрашивает о сохранении"}
}

// windowList — программы с настоящими окнами, без заголовков.
func windowList() []WinInfo {
	out, fg := []WinInfo{}, call(u32, "GetForegroundWindow")
	dwm := windows.NewLazySystemDLL("dwmapi.dll")
	for _, h := range enum(0) {
		if h == ag.bar || h == ag.over || h == ag.show || h == ag.ask || call(u32, "IsWindowVisible", h) == 0 || call(u32, "GetWindowTextLengthW", h) == 0 {
			continue
		}
		var cloaked uint32 // скрытые окна приостановленных приложений
		call(dwm, "DwmGetWindowAttribute", h, 14, uintptr(unsafe.Pointer(&cloaked)), 4)
		if cloaked != 0 && call(u32, "IsIconic", h) == 0 {
			continue
		}
		out = append(out, WinInfo{ownerPid(h), h == fg, call(u32, "IsIconic", h) != 0})
	}
	return out
}

// menu — просьбы ученика. Поток окна.
func (a *agentProc) menu() {
	a.mu.Lock()
	site, need, lesson := a.site, a.need, a.ui.Lesson
	a.mu.Unlock()
	if !lesson {
		return
	}
	needs := []string{"Нужна помощь", "Техническая проблема", "Задание готово"}
	m := call(u32, "CreatePopupMenu")
	defer call(u32, "DestroyMenu", m)
	for i, t := range needs {
		call(u32, "AppendMenuW", m, 0, uintptr(i+1), u16(t))
	}
	if site != "" {
		call(u32, "AppendMenuW", m, 0, 10, u16("Попросить открыть "+site))
	}
	if need != "" {
		call(u32, "AppendMenuW", m, 0, 11, u16("Отменить просьбу"))
	}
	var p point
	call(u32, "GetCursorPos", uintptr(unsafe.Pointer(&p)))
	call(u32, "SetForegroundWindow", a.bar)
	id := call(u32, "TrackPopupMenu", m, 0x100|0x20, uintptr(p.X), uintptr(p.Y), 0, a.bar, 0)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case id >= 1 && int(id) <= len(needs):
		a.need = needs[id-1]
	case id == 10:
		go a.out.send(Msg{T: "ask", Text: site})
		a.note, a.noteUntil = "Просьба отправлена учителю", time.Now().Add(4*time.Second)
	case id == 11:
		a.need = ""
	}
}

func (a *agentProc) volume(level string) Ack {
	rej := func(err error) Ack { return Ack{Status: stRejected, Reason: err.Error()} }
	v, m, err := getVolume()
	if err != nil {
		return rej(err)
	}
	a.mu.Lock()
	if !a.volSaved && level != "restore" { // для «Вернуть прежний звук»
		a.volOld, a.volSaved = [2]int{v, map[bool]int{true: 1}[m]}, true
	}
	old, saved := a.volOld, a.volSaved
	a.mu.Unlock()
	switch level {
	case "mute":
		err = setVolume(-1, true)
	case "restore":
		if saved {
			err = setVolume(old[0], old[1] == 1)
			a.mu.Lock()
			a.volSaved = false
			a.mu.Unlock()
		}
	default:
		n, e := strconv.Atoi(level)
		if e != nil || n < 0 || n > 100 {
			return Ack{Status: stRejected, Reason: "громкость от 0 до 100"}
		}
		err = setVolume(n, false)
	}
	if err != nil {
		return rej(err)
	}
	return Ack{Status: stApplied}
}

// launch открывает ярлык из меню «Пуск». Путь и параметры задать нельзя.
func launch(name string) Ack {
	name = strings.ToLower(strings.TrimSpace(name))
	if len([]rune(name)) < 3 {
		return Ack{Status: stRejected, Reason: "слишком короткое название"}
	}
	best := ""
	for _, id := range []*windows.KNOWNFOLDERID{windows.FOLDERID_CommonPrograms, windows.FOLDERID_Programs} {
		dir, err := windows.KnownFolderPath(id, 0)
		if err != nil {
			continue
		}
		filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.EqualFold(filepath.Ext(p), ".lnk") {
				return nil
			}
			n := strings.ToLower(strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)))
			if strings.Contains(n, name) && !strings.Contains(n, "uninstall") && !strings.Contains(n, "удал") && (best == "" || len(n) < len(filepath.Base(best))-4) {
				best = p
			}
			return nil
		})
	}
	if best == "" {
		return Ack{Status: stRejected, Reason: "в меню «Пуск» нет программы с таким названием"}
	}
	if call(windows.NewLazySystemDLL("shell32.dll"), "ShellExecuteW", 0, u16("open"), u16(best), 0, 0, 1) <= 32 {
		return Ack{Status: stRejected, Reason: "Windows не открыла программу"}
	}
	return Ack{Status: stApplied}
}

// syncProxy ведёт браузеры сеанса через фильтр и возвращает прежнюю настройку после урока. Под a.mu.
// Прежнее значение хранится в реестре ученика: его увидит и следующий запуск компонента.
func (a *agentProc) syncProxy(i int) bool {
	if i%8 != 0 {
		return a.proxyOn
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, proxyMark, registry.ALL_ACCESS)
	if err != nil {
		return false
	}
	defer k.Close()
	flags, pac, err := proxyGet()
	if err != nil {
		return false
	}
	ours := flags == 4|1 && pac == pacURL
	if a.ui.Proxy {
		if !ours {
			if pac != pacURL {
				k.SetDWordValue("Flags", flags)
				k.SetStringValue("Pac", pac)
			}
			ours = proxySet(4|1, pacURL) == nil
		}
	} else if pac == pacURL {
		f, _, e := k.GetIntegerValue("Flags")
		p, _, _ := k.GetStringValue("Pac")
		if e != nil {
			f, p = 1|8, ""
		}
		if proxySet(uint32(f), p) == nil {
			k.DeleteValue("Flags")
			k.DeleteValue("Pac")
		}
		ours = false
	}
	a.proxyOn = ours
	return ours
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

const ptrSize = unsafe.Sizeof(uintptr(0))

func inputSizes() (mouse, key uintptr) {
	return unsafe.Sizeof(mouseInput{}), unsafe.Sizeof(keyInput{})
}
