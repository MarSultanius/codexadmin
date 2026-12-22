package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

var errNotDone = errors.New("действие не завершено") // причину уже показала запущенная копия

// elevate запускает программу с правами администратора и ждёт её: разрешение спрашивает сама Windows.
func elevate(args string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	x := struct {
		Size, Mask            uint32
		Hwnd                  uintptr
		Verb, File, Args, Dir uintptr
		Show                  int32
		Inst, IDList, Class   uintptr
		Key                   uintptr
		HotKey                uint32
		Icon                  uintptr
		Process               windows.Handle
	}{Mask: 0x40 | 0x100, Verb: u16("runas"), File: u16(exe), Args: u16(args), Show: 1} // NOCLOSEPROCESS | NOASYNC
	x.Size = uint32(unsafe.Sizeof(x))
	if call(windows.NewLazySystemDLL("shell32.dll"), "ShellExecuteExW", uintptr(unsafe.Pointer(&x))) == 0 || x.Process == 0 {
		return errors.New("без прав администратора продолжить нельзя. Откройте программу ещё раз и нажмите «Да»")
	}
	defer windows.CloseHandle(x.Process)
	windows.WaitForSingleObject(x.Process, windows.INFINITE)
	var code uint32
	if windows.GetExitCodeProcess(x.Process, &code) == nil && code != 0 {
		return errNotDone
	}
	return nil
}

// ---- мастер ученика ----

type wizard struct {
	win, info            uintptr
	code, seat, who, srv uintptr
	buttons              map[uintptr]func()
	busy                 bool
	font                 uintptr
	us                   []account
	inst                 bool
}

var wz = &wizard{buttons: map[uintptr]func(){}}

const newStudent = "Создать запись «Ученик» без пароля и без прав администратора"

// setupStudent открывается двойным щелчком: права администратора, код рядом с программой и установка без вопросов.
func setupStudent() error {
	if !elevated() {
		if err := elevate(""); err != nil && err != errNotDone {
			message(err.Error())
		}
		return nil
	}
	return wz.run()
}

// pickStudent выбирает учётную запись учеников. sure — выбор однозначен и спрашивать не нужно.
func pickStudent(us []account, active string) (i int, sure bool) {
	plain, at := 0, -1
	for k, u := range us {
		if strings.EqualFold(u.Name, active) {
			at = k
		}
		if !u.Admin {
			plain++
		}
	}
	if at >= 0 && (!us[at].Admin || plain == 0) {
		return at, true
	}
	for k, u := range us {
		if !u.Admin {
			return k, false
		}
	}
	return at, false
}

// activeUser — кто сейчас вошёл в Windows. Права администратора могли дать под другой записью.
func activeUser() string {
	var p *uint16
	var n uint32
	w := windows.NewLazySystemDLL("wtsapi32.dll")
	if call(w, "WTSQuerySessionInformationW", 0, uintptr(windows.WTSGetActiveConsoleSessionId()), 5, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&n))) == 0 || p == nil {
		return ""
	}
	defer call(w, "WTSFreeMemory", uintptr(unsafe.Pointer(p)))
	return windows.UTF16PtrToString(p)
}

func codeBeside() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(exe), codeFile))
	if err != nil || len(b) > 200 {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff"))
}

func (z *wizard) child(class, text string, style uintptr, x, y, w, h int) uintptr {
	p := func(n int) uintptr { return uintptr(n * ag.scale / 96) }
	c := call(u32, "CreateWindowExW", 0, u16(class), u16(text), 0x50000000|style, p(x), p(y), p(w), p(h), z.win, 0, call(k32, "GetModuleHandleW", 0), 0)
	call(u32, "SendMessageW", c, 0x30, z.font, 1) // WM_SETFONT
	return c
}

func (z *wizard) button(text string, main bool, x, y, w int, f func()) {
	style := uintptr(0x10000)
	if main {
		style |= 1
	}
	z.buttons[z.child("BUTTON", text, style, x, y, w, 34)] = f
}

func (z *wizard) say(s string) {
	call(u32, "SetWindowTextW", z.info, u16(strings.ReplaceAll(s, "\n", "\r\n")))
}

func textOf(h uintptr) string {
	b := make([]uint16, 400)
	call(u32, "GetWindowTextW", h, uintptr(unsafe.Pointer(&b[0])), 400)
	return strings.TrimSpace(windows.UTF16ToString(b))
}

func (z *wizard) run() error {
	runtime.LockOSThread()
	dpiAware()
	ag.scale = screenDPI()
	z.inst = installed()
	inst, name := call(k32, "GetModuleHandleW", 0), u16("KlassSetup")
	registerClass(name, windows.NewCallback(func(h, m, w, l uintptr) uintptr {
		switch m {
		case 0x111: // WM_COMMAND
			if f := z.buttons[l]; f != nil && w>>16 == 0 {
				f()
				return 0
			}
			if w&0xFFFF == 2 && !z.busy { // Esc
				call(u32, "DestroyWindow", h)
				return 0
			}
		case 0x10:
			if z.busy { // обрыв посреди установки оставил бы половину
				return 0
			}
		case 0x02:
			call(u32, "PostQuitMessage", 0)
			return 0
		}
		return call(u32, "DefWindowProcW", h, m, w, l)
	}))
	z.font = call(g32, "CreateFontW", uintptr(-16*ag.scale/96), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 5, 0, u16("Segoe UI"))
	w, h := 560*ag.scale/96, 470*ag.scale/96
	z.win = call(u32, "CreateWindowExW", 0x10000, name, u16("Класс "+version+": ноутбук ученика"), 0x00CA0000, uintptr((metric(0)-w)/2), uintptr((metric(1)-h)/2), uintptr(w), uintptr(h), 0, 0, inst, 0)
	if z.win == 0 {
		return errors.New("окно установки не открылось")
	}
	auto := z.build()
	call(u32, "ShowWindow", z.win, 1)
	call(u32, "SetForegroundWindow", z.win)
	if auto {
		z.start()
	}
	pumpMessages(z.win)
	return nil
}

// build расставляет поля. true — всё известно, установку можно начинать сразу.
func (z *wizard) build() bool {
	const edit, combo = 0x00810080, 0x00210003 // рамка и Tab; список без ввода
	if z.inst {
		z.info = z.child("STATIC", "", 0, 24, 20, 500, 220)
		z.say("Программа уже установлена на этом ноутбуке.\n\nОбновить: поставить версию " + version + ", привязка к месту сохранится.\nСнять правила: аварийно вернуть интернет и программы.\nУдалить: убрать программу и вернуть прежние настройки.")
		z.button("Обновить", true, 24, 260, 150, func() {
			z.job("Обновляем", update, "Готово. Установлена версия "+version+".")
		})
		z.button("Снять правила", false, 186, 260, 150, func() { z.job("Снимаем правила", releaseLocal, "Правила урока сняты.") })
		z.button("Удалить", false, 348, 260, 150, func() {
			if call(u32, "MessageBoxW", z.win, u16("Удалить программу с этого ноутбука?"), u16("Класс"), 0x24) == 6 {
				z.job("Удаляем", uninstall, "Программа удалена, прежние настройки возвращены.")
			}
		})
		return false
	}
	code := codeBeside()
	z.child("STATIC", "Код с ноутбука преподавателя", 0, 24, 16, 500, 22)
	z.code = z.child("EDIT", code, edit, 24, 40, 500, 28)
	z.child("STATIC", "Место", 0, 24, 82, 140, 22)
	z.seat = z.child("COMBOBOX", "", combo, 24, 106, 140, 300)
	for _, t := range []string{"По порядку", "1", "2", "3", "4", "5", "6", "7", "8"} {
		call(u32, "SendMessageW", z.seat, 0x143, 0, u16(t))
	}
	call(u32, "SendMessageW", z.seat, 0x14E, 0, 0)
	z.child("STATIC", "Адрес преподавателя, если не найдётся сам", 0, 184, 82, 340, 22)
	z.srv = z.child("EDIT", "", edit, 184, 106, 340, 28)
	z.child("STATIC", "Под какой записью Windows работают ученики", 0, 24, 148, 500, 22)
	z.who = z.child("COMBOBOX", "", combo, 24, 172, 500, 300)
	var err error
	z.us, err = localAccounts()
	active := activeUser()
	known := false
	for _, u := range z.us {
		known = known || strings.EqualFold(u.Name, active)
	}
	if !known && active != "" { // запись домена: права администратора проверить нельзя
		z.us = append(z.us, account{Name: active})
	}
	for _, u := range z.us {
		t := u.Name
		if u.Admin {
			t += " (администратор)"
		}
		call(u32, "SendMessageW", z.who, 0x143, 0, u16(t))
	}
	call(u32, "SendMessageW", z.who, 0x143, 0, u16(newStudent))
	i, sure := pickStudent(z.us, active)
	if i < 0 {
		i = len(z.us)
	}
	call(u32, "SendMessageW", z.who, 0x14E, uintptr(i), 0)
	z.button("Установить", true, 24, 220, 160, z.start)
	z.info = z.child("STATIC", "", 0, 24, 272, 500, 140)
	_, _, bad := parseCode(code)
	switch {
	case err != nil:
		z.say(err.Error())
	case code == "":
		z.say("Код показывает программа преподавателя: «Меню» → «Установщик для учеников».")
	case !sure:
		z.say("Проверьте, под какой записью работают ученики, и нажмите «Установить».")
	}
	return err == nil && bad == nil && sure
}

// job выполняет долгое действие в стороне: окно остаётся живым.
func (z *wizard) job(what string, f func() error, done string) {
	z.work(what, func() (string, error) { return done, f() })
}

func (z *wizard) work(what string, f func() (string, error)) {
	if z.busy {
		return
	}
	z.busy = true
	for b := range z.buttons {
		call(u32, "EnableWindow", b, 0)
	}
	z.say(what + ". Не закрывайте окно.")
	go func() {
		t, err := f()
		if err != nil {
			t = "Не получилось: " + err.Error()
			for b := range z.buttons {
				call(u32, "EnableWindow", b, 1)
			}
		}
		z.busy = false
		z.say(t)
	}()
}

func (z *wizard) start() {
	code, server := textOf(z.code), textOf(z.srv)
	seat := int(int32(call(u32, "SendMessageW", z.seat, 0x147, 0, 0)))
	n := int(int32(call(u32, "SendMessageW", z.who, 0x147, 0, 0)))
	z.work("Устанавливаем: ищем преподавателя, привязываем ноутбук, запускаем службу", func() (string, error) {
		_, fp, err := parseCode(code)
		if err != nil {
			return "", err
		}
		if server == "" {
			if server = find(fp); server == "" {
				return "", errors.New("ноутбук преподавателя не найден. Откройте на нём программу «Класс», проверьте, что оба в одной сети, или впишите его адрес")
			}
		} else if !strings.Contains(server, ":") {
			server += ":" + coordPort
		}
		u, create := account{Name: "Ученик"}, n < 0 || n >= len(z.us)
		if !create {
			u = z.us[n]
		} else if err = createStudent(u.Name); err != nil {
			return "", err
		}
		if seat, err = install(server, code, "", u, seat); err != nil {
			return "", err
		}
		t := fmt.Sprintf("Готово. Это место %02d, ученики работают под записью «%s».\nПрограмма запускается вместе с Windows.", seat, u.Name)
		if create {
			t += "\nВыйдите из системы и войдите как «Ученик»."
		}
		if u.Admin {
			t += "\n\nВажно: это запись администратора, такой ученик может отключить программу. Для контрольных нужна обычная запись."
		}
		return t, nil
	})
}

func createStudent(name string) error {
	if out, err := hidden("net", "user", name, "/add", "/passwordchg:no", "/expires:never").CombinedOutput(); err != nil {
		return fmt.Errorf("учётная запись не создана: %s", oem(out))
	}
	// Группу «Пользователи» находим по SID: в разных Windows она называется по-разному.
	sid, err := windows.StringToSid("S-1-5-32-545")
	if err != nil {
		return err
	}
	g, _, _, err := sid.LookupAccount("")
	if err != nil {
		return err
	}
	hidden("net", "localgroup", g, name, "/add").Run() // обычно запись уже в группе
	return nil
}

// oem переводит вывод консольных программ в UTF-8.
func oem(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	n := call(k32, "MultiByteToWideChar", 1, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0, 0)
	if n == 0 {
		return ""
	}
	w := make([]uint16, n)
	call(k32, "MultiByteToWideChar", 1, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), uintptr(unsafe.Pointer(&w[0])), n)
	return strings.TrimSpace(windows.UTF16ToString(w))
}

func message(text string) {
	call(u32, "MessageBoxW", 0, u16(text), u16("Класс"), 0x40)
}

// ---- программа преподавателя ----

const teacherKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\KlassTeacher`

func teacherDir() string { return filepath.Join(os.Getenv("ProgramFiles"), "Klass Teacher") }
func teacherExe() string { return filepath.Join(teacherDir(), "KlassTeacher.exe") }

// placeTeacher ставит скачанную программу на место и открывает установленную. moved — эта копия своё сделала.
func placeTeacher() (moved bool, err error) {
	self, err := os.Executable()
	if err != nil || strings.EqualFold(self, teacherExe()) {
		return false, err
	}
	a, err := os.ReadFile(self)
	if err != nil {
		return false, err
	}
	if b, e := os.ReadFile(teacherExe()); e != nil || !bytes.Equal(a, b) {
		if len(processesOf(teacherExe())) > 0 {
			return false, errors.New("Программа «Класс» открыта. Закройте её через «Меню» → «Выход из программы» и запустите этот файл снова.")
		}
		if err = elevate("install"); err != nil {
			return false, err
		}
	}
	// Через Проводник: окно преподавателя должно работать без прав администратора.
	return true, exec.Command("explorer", teacherExe()).Start()
}

func processesOf(path string) (out []uint32) {
	w := newAppWatch()
	w.scan()
	for pid, p := range w.procs {
		if strings.EqualFold(p.path, path) {
			out = append(out, pid)
		}
	}
	return
}

const teacherRule = "Klass: преподаватель"

// installTeacher выполняется с правами администратора: программа, брандмауэр, ярлыки, запись для удаления.
func installTeacher() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(teacherDir(), 0o755); err != nil {
		return err
	}
	if err = writeExe(teacherExe(), b); err != nil {
		return err
	}
	hidden("netsh", "advfirewall", "firewall", "delete", "rule", "name="+teacherRule).Run()
	if err = hidden("netsh", "advfirewall", "firewall", "add", "rule", "name="+teacherRule, "dir=in", "action=allow", "program="+teacherExe(), "remoteip=localsubnet", "profile=any").Run(); err != nil {
		return fmt.Errorf("брандмауэр: %w", err)
	}
	for _, l := range teacherLinks() {
		if err = shortcut(l, teacherExe()); err != nil {
			return fmt.Errorf("ярлык: %w", err)
		}
	}
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, teacherKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	for n, v := range map[string]string{"DisplayName": "Класс: программа преподавателя", "DisplayVersion": version, "DisplayIcon": teacherExe(), "UninstallString": `"` + teacherExe() + `" uninstall`} {
		if err = k.SetStringValue(n, v); err != nil {
			return err
		}
	}
	return nil
}

func teacherLinks() (out []string) {
	for _, id := range []*windows.KNOWNFOLDERID{windows.FOLDERID_PublicDesktop, windows.FOLDERID_CommonPrograms} {
		if d, err := windows.KnownFolderPath(id, 0); err == nil {
			out = append(out, filepath.Join(d, "Класс.lnk"))
		}
	}
	return
}

// uninstallTeacher оставляет настройки класса в профиле: в них доверие всех ноутбуков.
func uninstallTeacher() error {
	for _, pid := range processesOf(teacherExe()) {
		if int(pid) != os.Getpid() && int(pid) != os.Getppid() { // родитель спросил права и ждёт нас
			return errors.New("закройте программу через «Меню» → «Выход из программы»")
		}
	}
	hidden("netsh", "advfirewall", "firewall", "delete", "rule", "name="+teacherRule).Run()
	for _, l := range teacherLinks() {
		os.Remove(l)
	}
	if err := registry.DeleteKey(registry.LOCAL_MACHINE, teacherKey); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	// Работающий файл Windows удалит при следующей перезагрузке.
	for _, p := range []string{teacherExe(), teacherDir()} {
		if q, err := windows.UTF16PtrFromString(p); err == nil && os.Remove(p) != nil {
			windows.MoveFileEx(q, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
		}
	}
	return nil
}

func shortcut(link, target string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	call(ole32, "CoInitializeEx", 0, 2)
	defer call(ole32, "CoUninitialize")
	id := func(a uint32) windows.GUID {
		return windows.GUID{Data1: a, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	}
	cls, iid, file := id(0x21401), id(0x214F9), id(0x10B)
	var l, f unsafe.Pointer
	if r := int32(call(ole32, "CoCreateInstance", uintptr(unsafe.Pointer(&cls)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&l)))); r < 0 || l == nil {
		return errors.New("Windows не создала ярлык")
	}
	defer com(l, 2)
	if err := com(l, 20, u16(target)); err != nil { // SetPath
		return err
	}
	if err := com(l, 0, uintptr(unsafe.Pointer(&file)), uintptr(unsafe.Pointer(&f))); err != nil {
		return err
	}
	defer com(f, 2)
	return com(f, 6, u16(link), 1) // Save
}
