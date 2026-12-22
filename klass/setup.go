package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var stdin = bufio.NewReader(os.Stdin)

func ask(q string) string {
	fmt.Print(q)
	s, err := stdin.ReadString('\n')
	if err != nil {
		fmt.Println("\nВвод прерван.")
		os.Exit(1)
	}
	return strings.TrimSpace(s)
}

func yes(q string) bool {
	a := strings.ToLower(ask(q + " (да/нет): "))
	return a == "да" || a == "д" || a == "y" || a == "yes"
}

func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// elevate перезапускает программу с правами администратора: Windows сама спросит разрешение.
func elevate(args string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if call(windows.NewLazySystemDLL("shell32.dll"), "ShellExecuteW", 0, u16("runas"), u16(exe), u16(args), 0, 1) <= 32 {
		return errors.New("без прав администратора продолжить нельзя")
	}
	return nil
}

// setupStudent — мастер, который открывается двойным щелчком.
func setupStudent() error {
	if !elevated() {
		return elevate("")
	}
	fmt.Printf("Класс %s. Ноутбук ученика, %s\n\n", version, windowsName())
	var err error
	if installed() {
		fmt.Println("Программа уже установлена. Что сделать?\n  1 — обновить до этой версии\n  2 — снять правила урока (аварийно)\n  3 — удалить программу\n  0 — ничего")
		switch ask("Номер: ") {
		case "1":
			if err = update(); err == nil {
				fmt.Println("Обновлено, привязка к месту сохранена.")
			}
		case "2":
			if err = releaseLocal(); err == nil {
				fmt.Println("Правила урока сняты.")
			}
		case "3":
			if yes("Удалить программу с этого ноутбука?") {
				if err = uninstall(); err == nil {
					fmt.Println("Удалено, прежние настройки возвращены.")
				}
			}
		}
	} else {
		err = wizard()
	}
	if err != nil {
		fmt.Println("\nОшибка:", err)
	}
	ask("\nНажмите Enter, чтобы закрыть окно.")
	return nil
}

func wizard() error {
	fmt.Println("Код и номер места возьмите в программе преподавателя: «Подключить ноутбук» на нужном месте.")
	code := ask("Код: ")
	_, fp, err := parseCode(code)
	if err != nil {
		return err
	}
	seat, err := strconv.Atoi(ask("Номер места (1–8): "))
	if err != nil || seat < 1 || seat > seatCount {
		return errors.New("номер места от 1 до 8")
	}
	fmt.Println("Ищу ноутбук преподавателя в сети...")
	server := find(fp)
	if server == "" {
		if server = ask("Не нашёлся сам. Введите имя или IP-адрес ноутбука преподавателя: "); server == "" {
			return errors.New("адрес не указан")
		}
		if !strings.Contains(server, ":") {
			server += ":" + coordPort
		}
	}
	us, err := localAccounts()
	if err != nil {
		return err
	}
	fmt.Println("\nПод какой учётной записью Windows работают ученики?")
	for i, u := range us {
		t := ""
		if u.Admin {
			t = "  (администратор)"
		}
		fmt.Printf("  %d — %s%s\n", i+1, u.Name, t)
	}
	fmt.Println("  0 — создать новую запись «Ученик» без пароля и без прав администратора")
	n, err := strconv.Atoi(ask("Номер: "))
	if err != nil || n < 0 || n > len(us) {
		return errors.New("нет такого номера")
	}
	u, create := account{Name: "Ученик"}, n == 0
	if !create {
		u = us[n-1]
	}
	if u.Admin {
		fmt.Printf("\nВНИМАНИЕ: «%s» — администратор. Такой ученик может отключить и удалить программу,\nа правила сайтов обойти. Надёжная защита возможна только с обычной учётной записью.\n", u.Name)
		if !yes("Всё равно продолжить?") {
			return errors.New("отменено")
		}
	}
	if !yes(fmt.Sprintf("\nЭтот ноутбук станет местом %02d, ученики работают под «%s». Верно?", seat, u.Name)) {
		return errors.New("отменено")
	}
	if create {
		if err := createStudent(u.Name); err != nil {
			return err
		}
	}
	if err := install(server, code, "", u, seat); err != nil {
		return err
	}
	fmt.Println("\nГотово. Программа запускается вместе с Windows.")
	if create {
		fmt.Println("Теперь выйдите из системы и войдите как «Ученик». Нужные программы и проекты проверьте под этой записью.")
	}
	return nil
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

// allowTeacher открывает вход из местной сети. Запускается один раз с правами администратора.
func allowTeacher() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	const name = "Klass: преподаватель"
	hidden("netsh", "advfirewall", "firewall", "delete", "rule", "name="+name).Run()
	return hidden("netsh", "advfirewall", "firewall", "add", "rule", "name="+name, "dir=in", "action=allow", "program="+exe, "remoteip=localsubnet").Run()
}

// firstRun спрашивает разрешение брандмауэра для этой копии программы один раз.
func firstRun(dir string) {
	exe, err := os.Executable()
	mark := filepath.Join(dir, "firewall.txt")
	if b, e := os.ReadFile(mark); err != nil || (e == nil && string(b) == exe) {
		return
	}
	if elevate("allow") == nil {
		writeFile(mark, []byte(exe))
	}
}

func message(text string) {
	call(u32, "MessageBoxW", 0, u16(text), u16("Класс"), 0x10)
}
