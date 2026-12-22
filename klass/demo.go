package main

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"time"
	"unsafe"

	"klass/slices"
)

// Demo — показ экрана преподавателя (Src 0) или работы ученика выбранным местам.
type Demo struct {
	Src   int   `json:"src"`
	Seats []int `json:"seats"`
	Full  bool  `json:"full"`
	Pause bool  `json:"pause"`
}

func (c *Coord) startDemo(d Demo) error {
	if len(d.Seats) == 0 {
		return errors.New("не выбраны места")
	}
	if d.Src != 0 { // чужой экран — только с согласия ученика
		if a := c.command(d.Src, "askShare", nil); a.Status != stApplied {
			return errors.New(a.Reason)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.Lesson == nil {
		return errNoLesson
	}
	d.Seats = slices.DeleteFunc(slices.Clone(d.Seats), func(n int) bool { return n == d.Src })
	c.demo = &d
	go c.runDemo(&d)
	c.log.add(Event{Author: c.whoLocked(), Lesson: c.st.Lesson.ID, Seat: d.Src, Type: "Показ экрана", Result: stApplied})
	return nil
}

func (c *Coord) stopDemo() {
	c.mu.Lock()
	c.demo = nil
	c.mu.Unlock()
}

func (c *Coord) runDemo(d *Demo) {
	var last, shown []byte
	var sent time.Time
	mode := "window"
	if d.Full {
		mode = "full"
	}
	for {
		t := time.Now()
		c.mu.Lock()
		if c.demo != d || c.st.Lesson == nil {
			c.mu.Unlock()
			break
		}
		pause := d.Pause
		var ks []*conn
		for _, n := range d.Seats {
			if k := c.conns[n]; k != nil {
				ks = append(ks, k)
			}
		}
		c.mu.Unlock()
		if !pause {
			if d.Src == 0 {
				last = nil
				if !locked() {
					last = capture(1280, 0)
				}
			} else {
				last, _ = c.getFrame(d.Src, 1280, 0)
			}
		}
		// Неизменный кадр повторяем раз в секунду: он же подтверждает, что показ идёт.
		if last != nil && (!bytes.Equal(last, shown) || time.Since(sent) > time.Second) {
			shown, sent = last, time.Now()
			for _, k := range ks {
				if k.demoBusy.CompareAndSwap(false, true) { // медленное место пропускает кадры, а не копит их
					go func(k *conn) {
						k.send(Msg{T: "demo", Text: mode})
						k.raw('F', last)
						k.demoBusy.Store(false)
					}(k)
				}
			}
		}
		if w := 160*time.Millisecond - time.Since(t); w > 0 {
			time.Sleep(w)
		}
	}
	c.mu.Lock()
	for _, n := range d.Seats {
		if k := c.conns[n]; k != nil && c.demo == nil {
			go k.send(Msg{T: "demo", Text: "off"})
		}
	}
	c.mu.Unlock()
}

// ---- сторона ученика ----

type demoView struct {
	pix  []byte // BGRA
	w, h int
	at   time.Time
	mode string
}

func (a *agentProc) demoFrame(jpg []byte) {
	img, err := jpeg.Decode(bytes.NewReader(jpg))
	if err != nil {
		return
	}
	b := img.Bounds()
	if b.Dx() > 4096 || b.Dy() > 4096 {
		return
	}
	pix := make([]byte, b.Dx()*b.Dy()*4)
	if y, ok := img.(*image.YCbCr); ok {
		ycbcrToBGRA(pix, y)
	} else {
		return
	}
	a.mu.Lock()
	fresh := a.demo.mode == ""
	mode := a.demoMode
	if mode == "" || !a.ui.Lesson {
		a.mu.Unlock()
		return
	}
	a.demo = demoView{pix, b.Dx(), b.Dy(), time.Now(), mode}
	a.mu.Unlock()
	if fresh {
		w := uintptr(1)
		if mode == "full" {
			w = 2
		}
		call(u32, "PostMessageW", a.show, wmDemo, w, 0)
	}
	call(u32, "InvalidateRect", a.show, 0, 0)
}

func (a *agentProc) demoOff() { // под a.mu
	a.demoMode = ""
	if a.demo.mode != "" {
		a.demo = demoView{}
		call(u32, "PostMessageW", a.show, wmDemo, 0, 0)
	}
}

func ycbcrToBGRA(dst []byte, m *image.YCbCr) {
	b := m.Rect
	i := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			yy := int32(m.Y[m.YOffset(x, y)]) * 0x10101
			c := m.COffset(x, y)
			cb, cr := int32(m.Cb[c])-128, int32(m.Cr[c])-128
			dst[i] = clamp8(yy + 116130*cb)
			dst[i+1] = clamp8(yy - 22554*cb - 46802*cr)
			dst[i+2] = clamp8(yy + 91881*cr)
			i += 4
		}
	}
}

func clamp8(v int32) byte {
	if v < 0 {
		return 0
	}
	if v >>= 16; v > 255 {
		return 255
	}
	return byte(v)
}

func (a *agentProc) paintDemo(dc uintptr, r rect) {
	a.mu.Lock()
	d := a.demo
	a.mu.Unlock()
	if d.mode == "" || len(d.pix) == 0 {
		return
	}
	bi := bmpHeader(d.w, d.h)
	W, H := int(r.R), int(r.B)
	w, h := W, d.h*W/d.w
	if h > H {
		w, h = d.w*H/d.h, H
	}
	x, y := (W-w)/2, (H-h)/2
	br := call(g32, "GetStockObject", 4)
	for _, q := range []rect{{0, 0, r.R, int32(y)}, {0, int32(y + h), r.R, r.B}, {0, 0, int32(x), r.B}, {int32(x + w), 0, r.R, r.B}} {
		q := q
		call(u32, "FillRect", dc, uintptr(unsafe.Pointer(&q)), br)
	}
	call(g32, "SetStretchBltMode", dc, 4)
	call(g32, "StretchDIBits", dc, uintptr(x), uintptr(y), uintptr(w), uintptr(h), 0, 0, uintptr(d.w), uintptr(d.h),
		uintptr(unsafe.Pointer(&d.pix[0])), uintptr(unsafe.Pointer(&bi)), 0, 0xCC0020)
}

type bmpInfo struct {
	Size         uint32
	W, H         int32
	Planes, Bits uint16
	Compression  uint32
	Rest         [6]uint32
}

func bmpHeader(w, h int) bmpInfo {
	return bmpInfo{Size: 40, W: int32(w), H: int32(-h), Planes: 1, Bits: 32}
}
