// Окно для проверки правил программ: check_live.py копирует его под именами klasstest*.exe.
package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

func main() {
	t, _ := windows.UTF16PtrFromString("klasstest")
	windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(t)), 0)
}
