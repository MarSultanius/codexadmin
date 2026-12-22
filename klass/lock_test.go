package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows/registry"
)

func TestLocks(t *testing.T) {
	prefix := fmt.Sprintf(`Software\KlassTest%d\`, os.Getpid())
	lockRoot, lockPrefix = registry.CURRENT_USER, prefix
	drop := func(p string) {}
	drop = func(p string) {
		if k, err := registry.OpenKey(registry.CURRENT_USER, p, registry.READ); err == nil {
			ns, _ := k.ReadSubKeyNames(-1)
			k.Close()
			for _, n := range ns {
				drop(p + `\` + n)
			}
			registry.DeleteKey(registry.CURRENT_USER, p)
		}
	}
	defer drop(prefix[:len(prefix)-1])
	set := func(path, name string, v uint32) {
		k, _, err := registry.CreateKey(registry.CURRENT_USER, prefix+path, registry.ALL_ACCESS)
		if err != nil {
			t.Fatal(err)
		}
		k.SetDWordValue(name, v)
		k.Close()
	}
	get := func(path, name string) string {
		k, err := registry.OpenKey(registry.CURRENT_USER, prefix+path, registry.QUERY_VALUE)
		if err != nil {
			return "нет"
		}
		defer k.Close()
		if n, _, err := k.GetIntegerValue(name); err == nil {
			return fmt.Sprint(n)
		}
		if s, _, err := k.GetStringValue(name); err == nil {
			return s
		}
		return "нет"
	}
	const usb, chrome = `SYSTEM\CurrentControlSet\Services\USBSTOR`, `SOFTWARE\Policies\Google\Chrome`
	set(usb, "Start", 3)
	set(chrome, "DownloadRestrictions", 1) // своя настройка администратора
	dir := t.TempDir()
	want := lockList(&Lesson{NoUSB: true, NoDown: true, NoExt: true}, "свой")
	if ch, err := setLocks(dir, want); err != nil || !ch {
		t.Fatal(ch, err)
	}
	if get(usb, "Start") != "4" || get(chrome, "DownloadRestrictions") != "3" || get(chrome+`\ExtensionInstallBlocklist`, "9001") != "*" || get(chrome+`\ExtensionInstallAllowlist`, "9001") != "свой" {
		t.Fatal("запреты не записаны")
	}
	if ch, err := setLocks(dir, want); err != nil || ch {
		t.Fatal("повтор не должен ничего менять", ch, err)
	}
	set(usb, "Start", 3) // кто-то вернул значение посреди урока
	if ch, _ := setLocks(dir, want); !ch || get(usb, "Start") != "4" {
		t.Fatal("запрет не восстановлен")
	}
	if _, err := setLocks(dir, lockList(&Lesson{NoUSB: true}, "")); err != nil || get(chrome, "DownloadRestrictions") != "1" || get(usb, "Start") != "4" {
		t.Fatal("частичное снятие", err)
	}
	// Новый запуск после сбоя знает прежние значения только из файла.
	if _, err := setLocks(dir, nil); err != nil || get(usb, "Start") != "3" || get(chrome, "DownloadRestrictions") != "1" {
		t.Fatal("прежние значения не вернулись", err)
	}
	if k, err := registry.OpenKey(registry.CURRENT_USER, prefix+`SOFTWARE\Policies\Vivaldi`, registry.READ); err == nil {
		k.Close()
		t.Fatal("остался пустой раздел политики")
	}
	if fileExists(filepath.Join(dir, "locks.json")) {
		t.Fatal("остался файл состояния")
	}
}

func TestLockListBreak(t *testing.T) {
	if len(lockList(nil, "")) != 0 || len(lockList(&Lesson{NoUSB: true, NoDown: true, Break: true}, "")) != 0 {
		t.Fatal("вне урока и на перемене запретов быть не должно")
	}
}

func TestUpdate(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	old := updKey
	updKey = hex.EncodeToString(pub)
	defer func() { updKey = old }()
	sign := func(body, ver string) []byte {
		b := []byte(body + fmt.Sprintf("%-8s", ver) + updMagic)
		return append(b, ed25519.Sign(key, b)...)
	}
	b := sign("программа", "9.1")
	if v, err := openUpdate(b); err != nil || v != "9.1" {
		t.Fatal(v, err)
	}
	for i := range b {
		x := append([]byte(nil), b...)
		x[i] ^= 1
		if _, err := openUpdate(x); err == nil {
			t.Fatal("принята испорченная программа, байт", i)
		}
	}
	if _, err := openUpdate(nil); err == nil {
		t.Fatal("принят пустой файл")
	}
	if !newer("0.10", "0.9") || newer("0.3", "0.3") || newer("0.2", "0.3") || !newer("0.3.1", "0.3") {
		t.Fatal("сравнение версий")
	}
	exe := filepath.Join(t.TempDir(), "k.exe")
	os.WriteFile(exe, []byte("прежняя"), 0o755)
	if err := swapExe(exe, []byte("новая")); err != nil {
		t.Fatal(err)
	}
	read := func() string { b, _ := os.ReadFile(exe); return string(b) }
	for i := 0; i < 3; i++ {
		if guardUpdate(exe) || read() != "новая" {
			t.Fatal("рано вернули прежнюю версию")
		}
	}
	if !guardUpdate(exe) || read() != "прежняя" || guardUpdate(exe) {
		t.Fatal("прежняя версия не вернулась")
	}
}

func TestClassCode(t *testing.T) {
	r := newRig(t)
	code, err := r.c.newCode(0, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range [][2]int{{0, 1}, {3, 3}, {0, 2}, {0, 4}} { // по порядку, минуя занятое
		if cfg, err := enroll(r.addr, code, x[0]); err != nil || cfg.Seat != x[1] {
			t.Fatal(x, cfg, err)
		}
	}
	if _, err := enroll(r.addr, code, 3); err == nil {
		t.Fatal("занятое место отдано второй раз")
	}
	if _, err := enroll(r.addr, code, 99); err == nil {
		t.Fatal("несуществующее место")
	}
}

func TestPickStudent(t *testing.T) {
	a, s, x := account{"Админ", true}, account{"Ученик", false}, account{"Гость", false}
	for _, c := range []struct {
		us     []account
		active string
		i      int
		sure   bool
	}{{[]account{a, s}, "ученик", 1, true}, {[]account{a, s}, "Админ", 1, false}, {[]account{a}, "Админ", 0, true}, {[]account{a, x, s}, "", 1, false}, {nil, "", -1, false}} {
		if i, sure := pickStudent(c.us, c.active); i != c.i || sure != c.sure {
			t.Error(c, i, sure)
		}
	}
}

func TestPoll(t *testing.T) {
	r := newRig(t)
	cl, _, _ := startSeat(t, t.TempDir(), r.enroll(t, 1))
	p := Poll{Q: "Понятно?", Opts: []string{"Да", "Нет"}, Seats: []int{1}}
	if _, err := r.c.startPoll(p); err == nil {
		t.Fatal("опрос без урока")
	}
	if err := r.c.start(Template{Name: "Тест", Minutes: 5, NoUSB: true, MaxTabs: 4}, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "урок на месте", func() bool { cl.mu.Lock(); defer cl.mu.Unlock(); return cl.pol.Lesson != nil && cl.maxTabs() == 4 })
	out, err := r.c.startPoll(p)
	if err != nil || out[1].Status != stApplied {
		t.Fatal(out, err)
	}
	id := r.c.poll.ID
	cl.fromAgent(Msg{Agent: &AgentInfo{Bar: true, Poll: id, Vote: 2}}, nil)
	eventually(t, "ответ", func() bool { r.c.mu.Lock(); defer r.c.mu.Unlock(); return r.c.poll.Votes[1] == 2 })
	if a := r.c.command(1, "update", map[string]string{"off": "0", "size": "3", "data": "AAAA"}); a.Status != stRejected {
		t.Fatal("обновление посреди урока")
	}
	if (&Poll{Q: "x", Opts: []string{"один"}}).validate() == nil {
		t.Fatal("опрос из одного варианта")
	}
}

func TestDownmix(t *testing.T) {
	// два канала int16: левый 16384, правый 0 → среднее 8192, шаг 2 оставляет один отсчёт из двух
	in := bytes.Repeat([]byte{0, 0x40, 0, 0}, 4)
	out := downmix(in, 2, 2, false)
	if len(out) != 4 || int16(uint16(out[0])|uint16(out[1])<<8) != 8191 {
		t.Fatal(out)
	}
}

func TestInkOnFrame(t *testing.T) { // рисунок попадает в кадр, лупа не выходит за экран
	m := monitor(0)
	s := boardState{white: true, ink: []stroke{{"rect", 0x0000FF, []point{{m.L + 100, m.T + 100}, {m.R - 100, m.B - 100}}}}}
	b := grab(640, m, 0, func(dc uintptr, w, h int) { s.decorate(dc, m, w, h) })
	if b == nil {
		t.Skip("нет рабочего стола")
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	k := float64(img.Bounds().Dx()) / float64(m.R-m.L)
	red := func(x, y int) bool { r, g, b, _ := img.At(x, y).RGBA(); return r>>8 > 150 && g>>8 < 140 && b>>8 < 140 }
	if !red(img.Bounds().Dx()/2, int(100*k)) || red(img.Bounds().Dx()/2, img.Bounds().Dy()/2) {
		t.Fatal("рамка не там")
	}
	if z := zoomAt(rect{0, 0, 1000, 600}, point{990, 5}); z != (rect{500, 0, 1000, 300}) {
		t.Fatal(z)
	}
}

func TestShortcut(t *testing.T) {
	p := filepath.Join(t.TempDir(), "Класс.lnk")
	if err := shortcut(p, os.Args[0]); err != nil || !fileExists(p) {
		t.Fatal(err)
	}
}

func TestTouchQuery(t *testing.T) { // только чтение: запрос устройств выполняется без ошибок
	if _, err := powershell(touchFind); err != nil {
		t.Log("Windows без Get-PnpDevice, «Только учитель» на сенсорном экране будет отклонён:", err)
	}
}
