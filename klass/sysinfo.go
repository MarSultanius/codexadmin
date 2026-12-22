package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Tech — техническое состояние ноутбука. -1 означает «нет данных».
type Tech struct {
	Battery int    `json:"battery"`
	Plugged bool   `json:"plugged"`
	Wifi    int    `json:"wifi"`
	Disk    int    `json:"disk"` // свободно, ГБ
	RAM     int    `json:"ram"`
	CPU     int    `json:"cpu"`
	Windows string `json:"windows"`
	Name    string `json:"name"`
	MAC     string `json:"mac"`
}

func has(d *windows.LazyDLL, name string) bool { return d.NewProc(name).Find() == nil }

func windowsName() string {
	v := windows.RtlGetVersion()
	n := fmt.Sprintf("Windows %d.%d", v.MajorVersion, v.MinorVersion)
	switch {
	case v.MajorVersion == 10 && v.BuildNumber >= 22000:
		n = "Windows 11"
	case v.MajorVersion == 10:
		n = "Windows 10"
	case v.MajorVersion == 6 && v.MinorVersion == 1:
		n = "Windows 7"
	case v.MajorVersion == 6 && v.MinorVersion == 3:
		n = "Windows 8.1"
	}
	return fmt.Sprintf("%s (%d)", n, v.BuildNumber)
}

type techProbe struct{ idle, total uint64 }

func (t *techProbe) read() Tech {
	s := Tech{Battery: -1, Wifi: wifiSignal(), CPU: -1, Windows: windowsName()}
	s.Name, _ = os.Hostname()
	var p struct {
		AC, Flag, Percent, Saver byte
		Life, Full               uint32
	}
	if call(k32, "GetSystemPowerStatus", uintptr(unsafe.Pointer(&p))) != 0 {
		s.Plugged = p.AC == 1
		if p.Flag&128 == 0 && p.Percent <= 100 {
			s.Battery = int(p.Percent)
		}
	}
	var free uint64
	root, _ := windows.UTF16PtrFromString(os.Getenv("SystemDrive") + `\`)
	if windows.GetDiskFreeSpaceEx(root, &free, nil, nil) == nil {
		s.Disk = int(free >> 30)
	}
	m := struct {
		Size, Load uint32
		_          [7]uint64
	}{Size: 64}
	if call(k32, "GlobalMemoryStatusEx", uintptr(unsafe.Pointer(&m))) != 0 {
		s.RAM = int(m.Load)
	}
	var i, k, u windows.Filetime
	if call(k32, "GetSystemTimes", uintptr(unsafe.Pointer(&i)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u))) != 0 {
		f := func(x windows.Filetime) uint64 { return uint64(x.HighDateTime)<<32 | uint64(x.LowDateTime) }
		idle, total := f(i), f(k)+f(u) // время ядра включает простой
		if d := total - t.total; t.total != 0 && d > 0 {
			s.CPU = 100 - int((idle-t.idle)*100/d)
		}
		t.idle, t.total = idle, total
	}
	return s
}

// macTo — адрес сетевой карты, через которую идёт связь с преподавателем: нужен для пробуждения.
func macTo(local net.Addr) string {
	a, ok := local.(*net.TCPAddr)
	if !ok {
		return ""
	}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		as, _ := i.Addrs()
		for _, x := range as {
			if n, ok := x.(*net.IPNet); ok && n.IP.Equal(a.IP) {
				return i.HardwareAddr.String()
			}
		}
	}
	return ""
}

func wifiSignal() int {
	w := windows.NewLazySystemDLL("wlanapi.dll")
	if w.Load() != nil {
		return -1
	}
	var ver uint32
	var h uintptr
	if call(w, "WlanOpenHandle", 2, 0, uintptr(unsafe.Pointer(&ver)), uintptr(unsafe.Pointer(&h))) != 0 {
		return -1
	}
	defer call(w, "WlanCloseHandle", h, 0)
	var list unsafe.Pointer
	if call(w, "WlanEnumInterfaces", h, 0, uintptr(unsafe.Pointer(&list))) != 0 || list == nil {
		return -1
	}
	defer call(w, "WlanFreeMemory", uintptr(list))
	n := *(*uint32)(list)
	for i := uint32(0); i < n && i < 8; i++ {
		info := unsafe.Add(list, 8+uintptr(i)*532) // WLAN_INTERFACE_INFO: GUID, имя 256 символов, состояние
		var size uint32
		var data unsafe.Pointer
		if call(w, "WlanQueryInterface", h, uintptr(info), 7, 0, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&data)), 0) != 0 || data == nil {
			continue
		}
		q := -1
		if size >= 580 {
			q = int(*(*uint32)(unsafe.Add(data, 576))) // wlanSignalQuality в WLAN_CONNECTION_ATTRIBUTES
		}
		call(w, "WlanFreeMemory", uintptr(data))
		return q
	}
	return -1
}

func wake(mac string) error {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return errors.New("адрес сетевой карты неизвестен: место ещё не подключалось")
	}
	b := []byte{255, 255, 255, 255, 255, 255}
	for i := 0; i < 16; i++ {
		b = append(b, hw...)
	}
	c, err := net.Dial("udp4", "255.255.255.255:9")
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write(b)
	return err
}

// ---- звук: Core Audio, есть во всех Windows начиная с Vista ----

var (
	clsidEnum  = windows.GUID{Data1: 0xBCDE0395, Data2: 0xE52F, Data3: 0x467C, Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidEnum    = windows.GUID{Data1: 0xA95664D2, Data2: 0x9614, Data3: 0x4F35, Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidVolume  = windows.GUID{Data1: 0x5CDF2C82, Data2: 0x841E, Data3: 0x4546, Data4: [8]byte{0x97, 0x22, 0x0C, 0xF7, 0x40, 0x78, 0x22, 0x9A}}
	eventGUID  windows.GUID
	ole32      = windows.NewLazySystemDLL("ole32.dll")
	errNoSound = errors.New("звуковое устройство не найдено")
)

// com вызывает метод n интерфейса p.
func com(p unsafe.Pointer, n int, a ...uintptr) error {
	vt := *(*unsafe.Pointer)(p)
	fn := *(*uintptr)(unsafe.Add(vt, uintptr(n)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{uintptr(p)}, a...)...)
	if int32(r) < 0 {
		return syscall.Errno(r)
	}
	return nil
}

func withVolume(f func(v unsafe.Pointer) error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	call(ole32, "CoInitializeEx", 0, 0)
	defer call(ole32, "CoUninitialize")
	var en, dev, vol unsafe.Pointer
	if int32(call(ole32, "CoCreateInstance", uintptr(unsafe.Pointer(&clsidEnum)), 0, 23, uintptr(unsafe.Pointer(&iidEnum)), uintptr(unsafe.Pointer(&en)))) < 0 {
		return errNoSound
	}
	defer com(en, 2)
	if com(en, 4, 0, 1, uintptr(unsafe.Pointer(&dev))) != nil || dev == nil {
		return errNoSound
	}
	defer com(dev, 2)
	if com(dev, 3, uintptr(unsafe.Pointer(&iidVolume)), 23, 0, uintptr(unsafe.Pointer(&vol))) != nil || vol == nil {
		return errNoSound
	}
	defer com(vol, 2)
	return f(vol)
}

// getVolume: громкость 0–100 и признак «без звука».
func getVolume() (level int, muted bool, err error) {
	err = withVolume(func(v unsafe.Pointer) error {
		var f float32
		var m int32
		if err := com(v, 9, uintptr(unsafe.Pointer(&f))); err != nil {
			return err
		}
		if err := com(v, 15, uintptr(unsafe.Pointer(&m))); err != nil {
			return err
		}
		level, muted = int(f*100+0.5), m != 0
		return nil
	})
	return
}

// setVolume меняет громкость шагами VolumeStepUp/Down: у этих методов нет аргумента float,
// который syscall в 64-битной программе не умеет передать.
func setVolume(level int, muted bool) error {
	return withVolume(func(v unsafe.Pointer) error {
		m := uintptr(0)
		if muted {
			m = 1
		}
		if err := com(v, 14, m, uintptr(unsafe.Pointer(&eventGUID))); err != nil && err != syscall.Errno(1) {
			return err
		}
		for i := 0; i < 200 && level >= 0; i++ {
			var f float32
			if err := com(v, 9, uintptr(unsafe.Pointer(&f))); err != nil {
				return err
			}
			now := int(f*100 + 0.5)
			if d := now - level; d >= -1 && d <= 1 {
				return nil
			} else if d < 0 {
				com(v, 17, uintptr(unsafe.Pointer(&eventGUID)))
			} else {
				com(v, 18, uintptr(unsafe.Pointer(&eventGUID)))
			}
		}
		return nil
	})
}

// ---- буфер обмена и прокси сеанса ----

func clearClipboard() {
	if call(u32, "CountClipboardFormats") == 0 || call(u32, "OpenClipboard", 0) == 0 {
		return
	}
	call(u32, "EmptyClipboard")
	call(u32, "CloseClipboard")
}

const proxyMark = `Software\KlassStudent`

type connOption struct {
	Opt uint32
	_   [unsafe.Sizeof(uintptr(0)) - 4]byte
	Val uint64 // объединение: число, строка или дата
}

type connList struct {
	Size  uint32
	_     [unsafe.Sizeof(uintptr(0)) - 4]byte
	Conn  uintptr
	Count uint32
	Err   uint32
	Opts  unsafe.Pointer
}

var wininet = windows.NewLazySystemDLL("wininet.dll")

// proxyGet возвращает флаги (1 напрямую, 2 прокси, 4 PAC, 8 автоопределение) и адрес PAC.
func proxyGet() (flags uint32, pac string, err error) {
	o := [2]connOption{{Opt: 1}, {Opt: 4}}
	l := connList{Count: 2, Opts: unsafe.Pointer(&o[0])}
	l.Size = uint32(unsafe.Sizeof(l))
	n := l.Size
	if call(wininet, "InternetQueryOptionW", 0, 75, uintptr(unsafe.Pointer(&l)), uintptr(unsafe.Pointer(&n))) == 0 {
		return 0, "", errors.New("настройки сети не читаются")
	}
	if p := uintptr(o[1].Val); p != 0 {
		pac = windows.UTF16PtrToString(*(**uint16)(unsafe.Pointer(&p)))
		call(k32, "GlobalFree", p)
	}
	return uint32(o[0].Val), pac, nil
}

func proxySet(flags uint32, pac string) error {
	s, err := windows.UTF16PtrFromString(pac)
	if err != nil {
		return err
	}
	o := [2]connOption{{Opt: 1, Val: uint64(flags)}, {Opt: 4, Val: uint64(uintptr(unsafe.Pointer(s)))}}
	l := connList{Count: 2, Opts: unsafe.Pointer(&o[0])}
	l.Size = uint32(unsafe.Sizeof(l))
	ok := call(wininet, "InternetSetOptionW", 0, 75, uintptr(unsafe.Pointer(&l)), uintptr(l.Size))
	runtime.KeepAlive(s)
	if ok == 0 {
		return errors.New("Windows не приняла настройку сети")
	}
	call(wininet, "InternetSetOptionW", 0, 39, 0, 0) // SETTINGS_CHANGED
	call(wininet, "InternetSetOptionW", 0, 37, 0, 0) // REFRESH
	return nil
}
