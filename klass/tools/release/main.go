// release готовит программы к выпуску: манифест, значок, сведения о версии и подпись обновлений.
//
//	release res ФАЙЛ ВЕРСИЯ НАЗВАНИЕ     вписать ресурсы в exe
//	release sign ФАЙЛ КУДА ВЕРСИЯ        подписать программу ученика
//	release key                          показать открытый ключ, при первом запуске создать пару
//
// Закрытый ключ лежит в ~/.klass/release.key и в репозиторий не попадает.
package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

const manifest = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
<trustInfo xmlns="urn:schemas-microsoft-com:asm.v3"><security><requestedPrivileges><requestedExecutionLevel level="asInvoker" uiAccess="false"/></requestedPrivileges></security></trustInfo>
<compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1"><application>
<supportedOS Id="{35138b9a-5d96-4fbd-8e2d-a2440225f93a}"/><supportedOS Id="{4a2f28e3-53b9-4441-ba9c-d69d4a4a6e38}"/><supportedOS Id="{1f676c76-80e1-4239-95bb-83d0f6d0da78}"/><supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/></application></compatibility>
<application xmlns="urn:schemas-microsoft-com:asm.v3"><windowsSettings><dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware><dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2</dpiAwareness></windowsSettings></application>
<dependency><dependentAssembly><assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/></dependentAssembly></dependency>
</assembly>`

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "Ошибка:", err)
		os.Exit(1)
	}
}

// icon — сетка класса 2 × 2, одно место выделено.
func icon(n int) []byte {
	m := image.NewRGBA(image.Rect(0, 0, n, n))
	g := n / 10
	if g < 1 {
		g = 1
	}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			m.Set(x, y, color.RGBA{0x1c, 0x5a, 0x4a, 255})
			cell := (n - 3*g) / 2
			i, j := (x-g)/(cell+g), (y-g)/(cell+g)
			if x >= g && y >= g && i < 2 && j < 2 && (x-g)%(cell+g) < cell && (y-g)%(cell+g) < cell {
				c := color.RGBA{0xfb, 0xfa, 0xf6, 255}
				if i == 1 && j == 0 {
					c = color.RGBA{0xee, 0xc3, 0x6a, 255}
				}
				m.Set(x, y, c)
			}
		}
	}
	var b bytes.Buffer
	check(png.Encode(&b, m))
	return b.Bytes()
}

func wide(s string) []byte {
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, append(utf16.Encode([]rune(s)), 0))
	return b.Bytes()
}

// block — запись VERSIONINFO: длина, длина значения, вид, имя, значение, вложенные записи.
func block(name string, text bool, value []byte, kids ...[]byte) []byte {
	pad := func(b []byte) []byte {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	n, kind := len(value), uint16(0)
	if text {
		n, kind = n/2, 1
	}
	b := make([]byte, 6)
	b = append(pad(append(b, wide(name)...)), value...)
	for _, k := range kids {
		b = append(pad(b), k...)
	}
	binary.LittleEndian.PutUint16(b, uint16(len(b)))
	binary.LittleEndian.PutUint16(b[2:], uint16(n))
	binary.LittleEndian.PutUint16(b[4:], kind)
	return b
}

func versionInfo(file, version, title string) []byte {
	var a, c uint32
	fmt.Sscanf(version, "%d.%d", &a, &c)
	v := a<<16 | c
	var fixed bytes.Buffer
	binary.Write(&fixed, binary.LittleEndian, []uint32{0xFEEF04BD, 0x10000, v, 0, v, 0, 0x3F, 0, 0x40004, 1, 0, 0, 0})
	s := func(k, t string) []byte { return block(k, true, wide(t)) }
	return block("VS_VERSION_INFO", false, fixed.Bytes(),
		block("StringFileInfo", true, nil, block("041904b0", true, nil, s("FileDescription", title), s("FileVersion", version), s("ProductName", "Класс"), s("ProductVersion", version), s("OriginalFilename", filepath.Base(file)))),
		block("VarFileInfo", true, nil, block("Translation", false, []byte{0x19, 0x04, 0xb0, 0x04})))
}

func resources(file, version, title string) error {
	k := syscall.NewLazyDLL("kernel32.dll")
	p, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	h, _, err := k.NewProc("BeginUpdateResourceW").Call(uintptr(unsafe.Pointer(p)), 0)
	if h == 0 {
		return err
	}
	var bad error
	put := func(kind, id, lang uintptr, b []byte) {
		if r, _, err := k.NewProc("UpdateResourceW").Call(h, kind, id, lang, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b))); r == 0 {
			bad = err
		}
	}
	var dir bytes.Buffer
	sizes := []int{16, 32, 48, 256}
	binary.Write(&dir, binary.LittleEndian, []uint16{0, 1, uint16(len(sizes))})
	for i, n := range sizes {
		b := icon(n)
		put(3, uintptr(i+1), 0, b)
		dir.Write([]byte{byte(n), byte(n), 0, 0, 1, 0, 32, 0})
		binary.Write(&dir, binary.LittleEndian, uint32(len(b)))
		binary.Write(&dir, binary.LittleEndian, uint16(i+1))
	}
	put(14, 1, 0, dir.Bytes())
	put(24, 1, 0x409, []byte(manifest))
	put(16, 1, 0x419, versionInfo(file, version, title))
	discard := uintptr(0)
	if bad != nil {
		discard = 1
	}
	if r, _, err := k.NewProc("EndUpdateResourceW").Call(h, discard); r == 0 && bad == nil {
		bad = err
	}
	return bad
}

func key() (ed25519.PrivateKey, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	p := filepath.Join(home, ".klass", "release.key")
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		_, k, err := ed25519.GenerateKey(nil)
		if err != nil {
			return nil, err
		}
		if err = os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return nil, err
		}
		return k, os.WriteFile(p, []byte(hex.EncodeToString(k.Seed())), 0o600)
	}
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(string(bytes.TrimSpace(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("повреждён " + p)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func main() {
	a := os.Args[1:]
	switch {
	case len(a) == 4 && a[0] == "res":
		check(resources(a[1], a[2], a[3]))
	case len(a) == 4 && a[0] == "sign":
		k, err := key()
		check(err)
		b, err := os.ReadFile(a[1])
		check(err)
		b = append(b, fmt.Sprintf("%-8s", a[3])...)
		b = append(b, "KLASSUP1"...)
		check(os.WriteFile(a[2], append(b, ed25519.Sign(k, b)...), 0o755))
	case len(a) == 1 && a[0] == "key":
		k, err := key()
		check(err)
		fmt.Println(hex.EncodeToString(k.Public().(ed25519.PublicKey)))
	default:
		check(errors.New("команды: res, sign, key"))
	}
}
