package main

import (
	"math"
	"runtime"
	"sync"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Инструменты показа на экране преподавателя: указка, перо, стрелка, рамка, доска, лупа.
// ink — прозрачный слой с рисунком, glass — почти невидимое окно, которое ловит мышь во время рисования.
// Рисунок наносится и на кадр, поэтому виден ученикам при показе и экрана, и одного окна.

type stroke struct {
	kind  string // pen | arrow | rect
	color uintptr
	pts   []point
}

type boardState struct {
	tool         string // "" — обычная мышь
	color        int
	ink          []stroke
	laser, white bool
	zoom, pause  bool
	active       bool
	area         rect
}

type board struct {
	mu               sync.Mutex
	once             sync.Once
	s                boardState
	bar, ink, glass  uintptr
	scale            int
	drawing          bool
	onPause, onClose func()
}

var bd = &board{}

const inkKey = 0x010203 // этот цвет слоя прозрачен

var inkColors = []struct {
	name string
	c    uintptr
}{{"Красный", 0x2A2AD8}, {"Синий", 0xC8601A}, {"Зелёный", 0x3C8A1E}, {"Жёлтый", 0x10C8F8}}

var boardButtons = []string{"Мышь", "Указка", "Перо", "Стрелка", "Рамка", "Цвет", "Стереть", "Доска", "Лупа", "Пауза", "Закончить"}

const boardBtn, boardGrip, wmBoard = 84, 22, 0x8000 + 20

func (b *board) state() boardState {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.s
	s.ink = append([]stroke(nil), s.ink...)
	for i := range s.ink {
		s.ink[i].pts = append([]point(nil), s.ink[i].pts...)
	}
	return s
}

func (b *board) start(area rect, onPause, onClose func()) {
	b.once.Do(func() {
		ready := make(chan struct{})
		go b.gui(ready)
		<-ready
	})
	b.mu.Lock()
	b.s = boardState{active: true, area: area}
	b.onPause, b.onClose, b.drawing = onPause, onClose, false
	b.mu.Unlock()
	call(u32, "PostMessageW", b.bar, wmBoard, 1, 0)
}

func (b *board) stop() {
	b.mu.Lock()
	on := b.s.active
	b.s = boardState{}
	b.mu.Unlock()
	if on {
		call(u32, "PostMessageW", b.bar, wmBoard, 0, 0)
	}
}

func (b *board) setPause(on bool) {
	b.mu.Lock()
	b.s.pause = on
	b.mu.Unlock()
	call(u32, "InvalidateRect", b.bar, 0, 0)
}

func (b *board) px(n int) int { return n * b.scale / 96 }

func (b *board) gui(ready chan struct{}) {
	runtime.LockOSThread()
	inst, name := call(k32, "GetModuleHandleW", 0), u16("KlassBoard")
	registerClass(name, windows.NewCallback(boardProc))
	b.scale = screenDPI()
	const base = 0x8 | 0x80 | 0x08000000 // TOPMOST | TOOLWINDOW | NOACTIVATE
	mk := func(title string, ex uintptr) uintptr {
		return call(u32, "CreateWindowExW", base|ex, name, u16(title), 0x80000000, 0, 0, 10, 10, 0, 0, inst, 0)
	}
	b.ink = mk("Класс: рисунок", 0x80000|0x20) // LAYERED | TRANSPARENT: мышь проходит насквозь
	call(u32, "SetLayeredWindowAttributes", b.ink, inkKey, 0, 1)
	b.glass = mk("Класс: рисование", 0x80000)
	call(u32, "SetLayeredWindowAttributes", b.glass, 0, 1, 2)
	b.bar = mk("Класс: инструменты показа", 0)
	call(u32, "SetWindowDisplayAffinity", b.bar, 0x11) // ученикам панель не видна (Windows 10 2004 и новее)
	close(ready)
	pumpMessages(0)
}

func (b *board) layout() {
	s := b.state()
	show := func(h uintptr, on bool, r rect) {
		if !on {
			call(u32, "ShowWindow", h, 0)
			return
		}
		call(u32, "SetWindowPos", h, ^uintptr(0), uintptr(r.L), uintptr(r.T), uintptr(r.R-r.L), uintptr(r.B-r.T), 0x10|0x40)
	}
	show(b.ink, s.active && (s.white || len(s.ink) > 0 || s.tool != ""), s.area)
	show(b.glass, s.active && s.tool != "", s.area)
	if !s.active {
		show(b.bar, false, rect{})
		return
	}
	if call(u32, "IsWindowVisible", b.bar) == 0 {
		w := int32(b.px(boardGrip + boardBtn*len(boardButtons)))
		x := (s.area.L + s.area.R - w) / 2
		show(b.bar, true, rect{x, s.area.T, x + w, s.area.T + int32(b.px(40))})
	} else {
		call(u32, "SetWindowPos", b.bar, ^uintptr(0), 0, 0, 0, 0, 0x13)
	}
	call(u32, "InvalidateRect", b.bar, 0, 0)
	call(u32, "InvalidateRect", b.ink, 0, 0)
}

func (b *board) click(i int) {
	b.mu.Lock()
	s := &b.s
	tools := map[int]string{2: "pen", 3: "arrow", 4: "rect"}
	var f func()
	switch i {
	case 0:
		s.tool, s.laser = "", false
	case 1:
		s.tool, s.laser = "", !s.laser
	case 2, 3, 4:
		s.tool = tools[i]
	case 5:
		s.color = (s.color + 1) % len(inkColors)
	case 6:
		s.ink = nil
	case 7:
		s.white = !s.white
	case 8:
		s.zoom = !s.zoom
	case 9:
		f = b.onPause
	case 10:
		f = b.onClose
	}
	b.mu.Unlock()
	if f != nil {
		go f()
	}
	b.layout()
}

func boardProc(h, msg, w, l uintptr) uintptr {
	b := bd
	switch msg {
	case 0x0F:
		var ps [128]byte
		dc := call(u32, "BeginPaint", h, uintptr(unsafe.Pointer(&ps[0])))
		var r rect
		call(u32, "GetClientRect", h, uintptr(unsafe.Pointer(&r)))
		if h == b.bar {
			b.paintBar(dc, r)
		} else if h == b.ink {
			b.paintInk(dc, r)
		}
		call(u32, "EndPaint", h, uintptr(unsafe.Pointer(&ps[0])))
		return 0
	case 0x14:
		return 1
	case 0x21: // не забираем фокус у презентации
		return 3
	case 0x84: // за левый край панель можно перетащить
		if h == b.bar {
			var r rect
			call(u32, "GetWindowRect", h, uintptr(unsafe.Pointer(&r)))
			if int32(int16(l)) < r.L+int32(b.px(boardGrip)) {
				return 2
			}
		}
	case 0x10:
		return 0
	case wmBoard:
		b.layout()
		return 0
	case 0x205: // правая кнопка возвращает обычную мышь
		if h == b.glass {
			b.click(0)
		}
		return 0
	case 0x201, 0x200, 0x202:
		if h == b.bar && msg == 0x202 {
			if i := (int(int16(l)) - b.px(boardGrip)) / b.px(boardBtn); i >= 0 && i < len(boardButtons) {
				b.click(i)
			}
		}
		if h == b.glass {
			b.pen(msg, int32(int16(l)), int32(int16(l>>16)))
		}
		return 0
	}
	return call(u32, "DefWindowProcW", h, msg, w, l)
}

func (b *board) pen(msg uintptr, x, y int32) {
	b.mu.Lock()
	s := &b.s
	p := point{x + s.area.L, y + s.area.T}
	switch {
	case msg == 0x201 && s.tool != "":
		b.drawing = true
		s.ink = append(s.ink, stroke{s.tool, inkColors[s.color].c, []point{p, p}})
	case b.drawing && len(s.ink) > 0:
		k := &s.ink[len(s.ink)-1]
		if k.kind == "pen" && len(k.pts) < 20000 {
			k.pts = append(k.pts, p)
		} else {
			k.pts[len(k.pts)-1] = p
		}
		if msg == 0x202 {
			b.drawing = false
		}
	default:
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()
	if msg == 0x201 {
		call(u32, "SetCapture", b.glass)
	} else if msg == 0x202 {
		call(u32, "ReleaseCapture")
	}
	call(u32, "InvalidateRect", b.ink, 0, 0)
}

func (b *board) paintBar(dc uintptr, r rect) {
	s := b.state()
	ag.scale = b.scale
	ag.draw(dc, r, 0x262A1D, "", 10, false)
	for i, t := range boardButtons {
		x := int32(b.px(boardGrip + i*boardBtn))
		q := rect{x + 1, 3, x + int32(b.px(boardBtn)) - 1, r.B - 3}
		on := (i == 0 && s.tool == "" && !s.laser) || (i == 1 && s.laser) || (i == 2 && s.tool == "pen") || (i == 3 && s.tool == "arrow") ||
			(i == 4 && s.tool == "rect") || (i == 7 && s.white) || (i == 8 && s.zoom) || (i == 9 && s.pause)
		c := uintptr(0x3A4030)
		if on {
			c = 0x4A5A1C
		}
		if i == 5 {
			t = inkColors[s.color].name
		}
		ag.draw(dc, q, c, t, 13, false)
		if on { // выбранное видно не только цветом
			fill(dc, rect{q.L, q.B - 3, q.R, q.B}, 0xFFFFFF)
		}
		if i == 5 {
			fill(dc, rect{q.L, q.B - 5, q.R, q.B}, inkColors[s.color].c)
		}
	}
}

func fill(dc uintptr, r rect, color uintptr) {
	br := call(g32, "CreateSolidBrush", color)
	call(u32, "FillRect", dc, uintptr(unsafe.Pointer(&r)), br)
	call(g32, "DeleteObject", br)
}

func (b *board) paintInk(dc uintptr, r rect) { // через память, чтобы рисунок не мигал
	s := b.state()
	mem := call(g32, "CreateCompatibleDC", dc)
	bmp := call(g32, "CreateCompatibleBitmap", dc, uintptr(r.R), uintptr(r.B))
	old := call(g32, "SelectObject", mem, bmp)
	bg := uintptr(inkKey)
	if s.white {
		bg = 0xFFFFFF
	}
	fill(mem, r, bg)
	drawInk(mem, s.ink, s.area, 1)
	call(g32, "BitBlt", dc, 0, 0, uintptr(r.R), uintptr(r.B), mem, 0, 0, 0xCC0020)
	call(g32, "SelectObject", mem, old)
	call(g32, "DeleteObject", bmp)
	call(g32, "DeleteDC", mem)
}

func scaled(p point, m rect, k float64) point {
	return point{int32(float64(p.X-m.L) * k), int32(float64(p.Y-m.T) * k)}
}

func drawInk(dc uintptr, ink []stroke, m rect, k float64) {
	width := math.Max(2, 5*k*float64(m.R-m.L)/1920)
	for _, s := range ink {
		pen := call(g32, "CreatePen", 0, uintptr(width+0.5), s.color)
		old := call(g32, "SelectObject", dc, pen)
		pts := make([]point, len(s.pts))
		for i, p := range s.pts {
			pts[i] = scaled(p, m, k)
		}
		a, z := pts[0], pts[len(pts)-1]
		switch s.kind {
		case "rect":
			pts = []point{a, {z.X, a.Y}, z, {a.X, z.Y}, a}
		case "arrow":
			pts = append([]point{a, z}, arrowHead(a, z, width*5)...)
		}
		call(g32, "Polyline", dc, uintptr(unsafe.Pointer(&pts[0])), uintptr(len(pts)))
		call(g32, "SelectObject", dc, old)
		call(g32, "DeleteObject", pen)
	}
}

func arrowHead(a, z point, size float64) []point {
	d := math.Atan2(float64(z.Y-a.Y), float64(z.X-a.X))
	side := func(t float64) point {
		return point{z.X - int32(size*math.Cos(d+t)), z.Y - int32(size*math.Sin(d+t))}
	}
	return []point{side(0.45), z, side(-0.45)}
}

// decorate наносит доску, рисунок и указку на уменьшенный кадр.
func (s *boardState) decorate(dc uintptr, m rect, w, h int) {
	k := float64(w) / float64(m.R-m.L)
	if s.white {
		fill(dc, rect{0, 0, int32(w), int32(h)}, 0xFFFFFF)
	}
	drawInk(dc, s.ink, m, k)
	if s.laser {
		var p point
		call(u32, "GetCursorPos", uintptr(unsafe.Pointer(&p)))
		q, r := scaled(p, m, k), int32(math.Max(7, 12*float64(w)/1280))
		br := call(g32, "CreateSolidBrush", 0x2020F0)
		pen := call(g32, "CreatePen", 0, 2, 0xFFFFFF)
		o1, o2 := call(g32, "SelectObject", dc, br), call(g32, "SelectObject", dc, pen)
		call(g32, "Ellipse", dc, uintptr(q.X-r), uintptr(q.Y-r), uintptr(q.X+r), uintptr(q.Y+r))
		call(g32, "SelectObject", dc, o1)
		call(g32, "SelectObject", dc, o2)
		call(g32, "DeleteObject", br)
		call(g32, "DeleteObject", pen)
	}
}

// zoomed — половина области вокруг курсора: ученики видят её вдвое крупнее.
func zoomed(m rect) rect {
	var p point
	call(u32, "GetCursorPos", uintptr(unsafe.Pointer(&p)))
	return zoomAt(m, p)
}

func zoomAt(m rect, p point) rect {
	w, h := (m.R-m.L)/2, (m.B-m.T)/2
	lim := func(v, lo, hi int32) int32 {
		if v > hi {
			v = hi
		}
		if v < lo {
			v = lo
		}
		return v
	}
	x, y := lim(p.X-w/2, m.L, m.R-w), lim(p.Y-h/2, m.T, m.B-h)
	return rect{x, y, x + w, y + h}
}

// demoFrame — кадр показа: монитор или одно окно, с рисунком и указкой.
func (b *board) demoFrame(mon int, win uintptr) []byte {
	s := b.state()
	m := monitor(mon)
	if win != 0 {
		if m = frameRect(win); m.R <= m.L || call(u32, "IsIconic", win) != 0 {
			return nil // окно свёрнуто: у учеников остаётся последний кадр
		}
	}
	if s.zoom {
		m = zoomed(m)
	}
	return grab(1280, m, win, func(dc uintptr, w, h int) { s.decorate(dc, m, w, h) })
}

// frameRect — видимые границы окна без невидимых полей Windows 10.
func frameRect(h uintptr) (r rect) {
	if call(windows.NewLazySystemDLL("dwmapi.dll"), "DwmGetWindowAttribute", h, 9, uintptr(unsafe.Pointer(&r)), 16) != 0 || r.R <= r.L {
		call(u32, "GetWindowRect", h, uintptr(unsafe.Pointer(&r)))
	}
	return
}

type WinTitle struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

// demoWindows — окна преподавателя, которые можно показать отдельно.
func demoWindows() []WinTitle {
	out := []WinTitle{}
	dwm, self := windows.NewLazySystemDLL("dwmapi.dll"), windows.GetCurrentProcessId()
	for _, h := range enum(0) {
		if call(u32, "IsWindowVisible", h) == 0 || winPid(h) == self || call(u32, "GetWindow", h, 4) != 0 || className(h) == "Progman" {
			continue
		}
		var cloaked uint32
		call(dwm, "DwmGetWindowAttribute", h, 14, uintptr(unsafe.Pointer(&cloaked)), 4)
		b := make([]uint16, 200)
		n := call(u32, "GetWindowTextW", h, uintptr(unsafe.Pointer(&b[0])), 200)
		if cloaked != 0 || n == 0 || utf8.RuneCountInString(windows.UTF16ToString(b)) == 0 {
			continue
		}
		out = append(out, WinTitle{int64(h), windows.UTF16ToString(b)})
	}
	return out
}

func registerClass(name, proc uintptr) {
	wc := struct {
		Size, Style              uint32
		Proc                     uintptr
		Extra, WndExtra          int32
		Inst, Icon, Cursor, Back uintptr
		Menu, Class, IconSm      uintptr
	}{Proc: proc, Inst: call(k32, "GetModuleHandleW", 0), Class: name, Cursor: call(u32, "LoadCursorW", 0, 32512), Back: 16}
	wc.Icon = call(u32, "LoadIconW", wc.Inst, 1)
	wc.Size = uint32(unsafe.Sizeof(wc))
	call(u32, "RegisterClassExW", uintptr(unsafe.Pointer(&wc)))
}

func screenDPI() int {
	d := int(call(u32, "GetDpiForSystem"))
	if d == 0 {
		dc := call(u32, "GetDC", 0)
		d = int(call(g32, "GetDeviceCaps", dc, 88))
		call(u32, "ReleaseDC", 0, dc)
	}
	return d
}

type winMsg struct {
	Hwnd    uintptr
	Msg     uint32
	W, L    uintptr
	Time    uint32
	Pt      point
	Private uint32
}

// pumpMessages крутит очередь окна; dialog включает переход по Tab.
func pumpMessages(dialog uintptr) {
	var m winMsg
	for int32(call(u32, "GetMessageW", uintptr(unsafe.Pointer(&m)), 0, 0, 0)) > 0 {
		if dialog != 0 && call(u32, "IsDialogMessageW", dialog, uintptr(unsafe.Pointer(&m))) != 0 {
			continue
		}
		call(u32, "TranslateMessage", uintptr(unsafe.Pointer(&m)))
		call(u32, "DispatchMessageW", uintptr(unsafe.Pointer(&m)))
	}
}
