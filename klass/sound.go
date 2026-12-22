package main

import (
	"errors"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Звук показа: то, что слышно на ноутбуке преподавателя, уходит ученикам одним каналом 16 бит, около 24 кГц.

var (
	iidClient  = windows.GUID{Data1: 0x1CB9AD4C, Data2: 0xDBFA, Data3: 0x4C32, Data4: [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidCapture = windows.GUID{Data1: 0xC8ADBD64, Data2: 0xE71E, Data3: 0x48A0, Data4: [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}
)

// i64 раскладывает 64-битный аргумент: в 32-битной программе он занимает два места.
func i64(v int64) []uintptr {
	if ptrSize == 4 {
		return []uintptr{uintptr(uint32(v)), uintptr(uint32(v >> 32))}
	}
	return []uintptr{uintptr(v)}
}

// downmix сводит кадры смесителя Windows к одному каналу и понижает частоту в step раз.
func downmix(b []byte, channels, step int, float bool) []byte {
	size := 2
	if float {
		size = 4
	}
	frame := channels * size
	out := make([]byte, 0, len(b)/frame/step*2)
	for i := 0; i+frame*step <= len(b); i += frame * step {
		sum := float32(0)
		for j := 0; j < channels*step; j++ {
			p := unsafe.Pointer(&b[i+j*size])
			if float {
				sum += *(*float32)(p)
			} else {
				sum += float32(*(*int16)(p)) / 32768
			}
		}
		v := sum / float32(channels*step)
		if v > 1 {
			v = 1
		} else if v < -1 {
			v = -1
		}
		s := int16(v * 32767)
		out = append(out, byte(s), byte(uint16(s)>>8))
	}
	return out
}

// loopback отдаёт звук кусками по 100 мс, пока on возвращает true. В тишине Windows кусков не даёт.
func loopback(on func() bool, put func(rate int, pcm []byte)) error {
	return withDevice(func(dev unsafe.Pointer) error {
		var cl, cp unsafe.Pointer
		if err := com(dev, 3, uintptr(unsafe.Pointer(&iidClient)), 23, 0, uintptr(unsafe.Pointer(&cl))); err != nil {
			return err
		}
		defer com(cl, 2)
		var f *struct {
			Tag, Channels     uint16
			Rate, Avg         uint32
			Align, Bits, Size uint16
			Valid             uint16
			Mask              [2]uint16
			Sub               [2]uint16
		}
		if err := com(cl, 8, uintptr(unsafe.Pointer(&f))); err != nil {
			return err
		}
		defer call(ole32, "CoTaskMemFree", uintptr(unsafe.Pointer(f)))
		float := f.Bits == 32 && (f.Tag == 3 || (f.Tag == 0xFFFE && f.Sub[0] == 3))
		if !float && f.Bits != 16 {
			return errors.New("формат звука не поддерживается")
		}
		a := append([]uintptr{0, 0x20000}, i64(2000000)...) // общий режим, LOOPBACK, запас 200 мс
		a = append(append(a, i64(0)...), uintptr(unsafe.Pointer(f)), 0)
		if err := com(cl, 3, a...); err != nil {
			return err
		}
		if err := com(cl, 14, uintptr(unsafe.Pointer(&iidCapture)), uintptr(unsafe.Pointer(&cp))); err != nil {
			return err
		}
		defer com(cp, 2)
		if err := com(cl, 10); err != nil {
			return err
		}
		defer com(cl, 11)
		step := (int(f.Rate) + 11025) / 22050
		if step < 1 {
			step = 1
		}
		rate, align := int(f.Rate)/step, int(f.Align)
		var raw []byte
		for on() {
			time.Sleep(20 * time.Millisecond)
			for {
				var n, flags uint32
				var p unsafe.Pointer
				if err := com(cp, 5, uintptr(unsafe.Pointer(&n))); err != nil {
					return err
				}
				if n == 0 {
					break
				}
				if err := com(cp, 3, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&flags)), 0, 0); err != nil {
					return err
				}
				if flags&2 != 0 { // SILENT
					raw = append(raw, make([]byte, int(n)*align)...)
				} else {
					raw = append(raw, unsafe.Slice((*byte)(p), int(n)*align)...)
				}
				com(cp, 4, uintptr(n))
			}
			for part := rate / 10 * step * align; len(raw) >= part; raw = raw[part:] {
				put(rate, downmix(raw[:part], int(f.Channels), step, float))
			}
		}
		return nil
	})
}

// player воспроизводит куски подряд. Отстал больше чем на секунду — лишнее пропускает.
type player struct {
	mu   sync.Mutex
	h    uintptr
	rate int
	q    []*waveBuf
}

type waveBuf struct {
	hdr struct {
		Data          uintptr
		Len, Recorded uint32
		User          uintptr
		Flags, Loops  uint32
		Next, Res     uintptr
	}
	pcm []byte // держит память, пока её читает Windows
}

var winmm = windows.NewLazySystemDLL("winmm.dll")

func (p *player) write(pcm []byte) {
	b := &waveBuf{pcm: pcm}
	b.hdr.Data, b.hdr.Len = uintptr(unsafe.Pointer(&pcm[0])), uint32(len(pcm))
	if call(winmm, "waveOutPrepareHeader", p.h, uintptr(unsafe.Pointer(&b.hdr)), unsafe.Sizeof(b.hdr)) == 0 &&
		call(winmm, "waveOutWrite", p.h, uintptr(unsafe.Pointer(&b.hdr)), unsafe.Sizeof(b.hdr)) == 0 {
		p.q = append(p.q, b)
	}
}

func (p *player) push(rate int, pcm []byte) error {
	if rate < 8000 || rate > 48000 || len(pcm) < 2 || len(pcm) > rate*2 {
		return errors.New("неверный звук")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.h != 0 && p.rate != rate {
		p.close()
	}
	if p.h == 0 {
		f := struct {
			Tag, Channels     uint16
			Rate, Avg         uint32
			Align, Bits, Size uint16
		}{1, 1, uint32(rate), uint32(rate * 2), 2, 16, 0}
		if call(winmm, "waveOutOpen", uintptr(unsafe.Pointer(&p.h)), ^uintptr(0), uintptr(unsafe.Pointer(&f)), 0, 0, 0) != 0 {
			p.h = 0
			return errNoSound
		}
		p.rate = rate
	}
	for len(p.q) > 0 && p.q[0].hdr.Flags&1 != 0 { // DONE
		call(winmm, "waveOutUnprepareHeader", p.h, uintptr(unsafe.Pointer(&p.q[0].hdr)), unsafe.Sizeof(p.q[0].hdr))
		p.q = p.q[1:]
	}
	if len(p.q) == 0 { // запас 200 мс сглаживает неровный Wi-Fi
		p.write(make([]byte, rate/5*2))
	}
	if len(p.q) < 10 {
		p.write(pcm)
	}
	return nil
}

func (p *player) close() { // под p.mu
	if p.h == 0 {
		return
	}
	call(winmm, "waveOutReset", p.h)
	for _, b := range p.q {
		call(winmm, "waveOutUnprepareHeader", p.h, uintptr(unsafe.Pointer(&b.hdr)), unsafe.Sizeof(b.hdr))
	}
	call(winmm, "waveOutClose", p.h)
	p.h, p.q = 0, nil
}

func (p *player) stop() { p.mu.Lock(); p.close(); p.mu.Unlock() }
