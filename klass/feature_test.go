package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func TestPBKDF2(t *testing.T) {
	// Контрольные значения PBKDF2-HMAC-SHA256.
	for iter, want := range map[int]string{1: "120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b", 4096: "c5e478d59288c841aa530db6845c4c8d962893a001ce4e11a4963873aa98134a"} {
		if got := hex.EncodeToString(pbkdf2("password", []byte("salt"), iter)); got != want {
			t.Fatal(iter, got)
		}
	}
}

func TestDefaultsAndRoles(t *testing.T) {
	t.Parallel()
	cfg := defaultConfig()
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	if err := r.c.setUser("Второй", "123456", false); err == nil {
		t.Fatal("первый пользователь без прав администратора")
	}
	if err := r.c.setUser("Админ", "секрет1", true); err != nil {
		t.Fatal(err)
	}
	if r.c.checkUser("админ", "секрет1") == nil || r.c.checkUser("Админ", "секрет2") != nil {
		t.Fatal("вход")
	}
	if r.c.dropUser("Админ") == nil || r.c.setUser("Админ", "секрет1", false) == nil {
		t.Fatal("остались без администратора")
	}
}

func TestClassRules(t *testing.T) {
	t.Parallel()
	c := newRig(t).c
	// Настройки версии 0.3 с идущим уроком: класс открывается, свои сайты в «Играх» остаются.
	c.st.Lesson = &Lesson{ID: "old", Ends: 1}
	c.st.Cfg = Config{Templates: []Template{{Name: "Практика"}}, Cats: []Category{{gamesCat, []string{"own.example"}}, {"Видео", []string{"youtube.com"}}}}
	if err := c.openClass(); err != nil {
		t.Fatal(err)
	}
	open := func(host string) bool {
		p := c.policyFor(1)
		return decideHost(p.webRules(nowMs()), p.active(nowMs()), host, false) == nil
	}
	for _, h := range []string{"own.example", "www.chess.com", "lichess.org", "shashki.online", "poki.com", "www.crazygames.com", "app-1.games.s3.yandex.net", "igry-na-dvoih.ru", "create.roblox.com"} {
		if open(h) {
			t.Error("игра открыта:", h)
		}
	}
	for _, h := range []string{"scratch.mit.edu", "blockly.games", "www.pygame.org", "code.org", "codecombat.com", "github.com", "youtube.com", "www.google.com", "immigration.gov"} {
		if !open(h) {
			t.Error("учебный сайт закрыт:", h)
		}
	}
	if err := c.addRule(TRule{Rule: Rule{Kind: "site", Effect: "block", Match: "domain", Target: "example.org"}, Seats: []int{1}}, 0); err != nil {
		t.Fatal(err)
	}
	if err := c.addCat("Видео", []int{1}, 5); err != nil {
		t.Fatal(err)
	}
	id := c.st.Lesson.ID
	if err := c.setRules(Template{}); err != nil {
		t.Fatal(err)
	}
	if !open("poki.com") || open("example.org") || open("youtube.com") || c.st.Lesson.ID != id {
		t.Fatal("общие правила меняются, правила места остаются")
	}
	// Истёкшее правило убирает tick.
	c.mu.Lock()
	for i := range c.st.Rules {
		if c.st.Rules[i].Until != 0 {
			c.st.Rules[i].Until = 1
		}
	}
	c.mu.Unlock()
	eventually(t, "чистка", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.st.Rules) == 1 })
	if err := c.addRule(ban(1), 0); err != nil {
		t.Fatal(err)
	}
	if err := c.undoLast(); err != nil || c.undoLast() == nil || len(c.st.Rules) != 1 {
		t.Fatal("отмена", err)
	}
	// Копия настроек без общих правил не ломает класс.
	x := Config{Templates: []Template{{Name: "Практика"}}}
	if err := x.validate(); err == nil {
		t.Fatal("нет категории «Игры», а настройки приняты")
	}
	// Ноутбук с версией 0.3 обновится, только если урок у него не идёт.
	c.mu.Lock()
	c.conns[2] = &conn{state: State{Client: "0.3"}}
	c.conns[3] = &conn{state: State{Client: "0.4"}}
	p2, p3 := c.policyFor(2), c.policyFor(3)
	delete(c.conns, 2)
	delete(c.conns, 3)
	c.mu.Unlock()
	if p2.Lesson != nil || p3.Lesson == nil {
		t.Fatal("урок для старой и новой версии")
	}
}

func TestSetLang(t *testing.T) { // окно переходит на другой язык клавиатуры
	win, tid := make(chan uintptr), uintptr(0)
	go func() {
		runtime.LockOSThread()
		h := call(u32, "CreateWindowExW", 0, u16("STATIC"), 0, 0, 0, 0, 1, 1, 0, 0, 0, 0)
		tid = call(k32, "GetCurrentThreadId")
		win <- h
		pumpMessages(h)
	}()
	h := <-win
	was := call(u32, "GetKeyboardLayout", tid) & 0xFFFF
	want := uintptr(0x419)
	if was == want {
		want = 0x409
	}
	// setLang ставит точный язык (им пользуется cycleLayout).
	setLang(h, want)
	eventually(t, "смена языка", func() bool { return call(u32, "GetKeyboardLayout", tid)&0xFFFF == want })
	setLang(h, was)
	eventually(t, "прежний язык", func() bool { return call(u32, "GetKeyboardLayout", tid)&0xFFFF == was })
	// cycleLayout переключает окно на другую раскладку, если их несколько.
	var all [32]uintptr
	if call(u32, "GetKeyboardLayoutList", 32, uintptr(unsafe.Pointer(&all[0]))) >= 2 {
		before := call(u32, "GetKeyboardLayout", tid) & 0xFFFF
		cycleLayout(h)
		eventually(t, "cycleLayout сменил раскладку", func() bool { return call(u32, "GetKeyboardLayout", tid)&0xFFFF != before })
	}
}

func TestNetOff(t *testing.T) {
	t.Parallel()
	c := newRig(t).c
	if err := c.setRules(Template{NetOff: true, Allow: []string{"example.org"}}); err != nil {
		t.Fatal(err)
	}
	p := c.policyFor(1)
	if decideHost(p.webRules(nowMs()), p.active(nowMs()), "example.org", false) == nil {
		t.Fatal("интернет закрыт, а сайт открыт")
	}
}

func TestSafeRel(t *testing.T) {
	for _, p := range []string{"", "..", "../a", "a/../../b", "/a", `a\b`, "c:x", "a:b", "nul.txt", "a//b", "a. ", "a/./b", "x\n"} {
		if _, err := safeRel(p); err == nil {
			t.Errorf("принято %q", p)
		}
	}
	if _, err := safeRel("проект/main (2).py"); err != nil {
		t.Error(err)
	}
}

func TestFind(t *testing.T) {
	findHost = "127.0.0.1"                            // иначе брандмауэр спросит разрешение для проверки
	findPort = strconv.Itoa(48000 + os.Getpid()%1000) // проверки 32 и 64 бита идут одновременно
	c := newRig(t).c
	go c.answerFind("0.0.0.0:47911")
	time.Sleep(200 * time.Millisecond)
	sum := sha256.Sum256(c.st.CA)
	if a := find(sum[:10]); !strings.HasSuffix(a, ":47911") {
		t.Fatal("преподаватель не найден:", a)
	}
	if a := find(make([]byte, 10)); a != "" {
		t.Fatal("ответ на чужой отпечаток")
	}
}

func TestStructSizes(t *testing.T) { // SendInput принимает только точный размер INPUT
	want := map[uintptr]uintptr{4: 28, 8: 40}[ptrSize]
	if a, b := inputSizes(); a != want || b != want {
		t.Fatal(a, b, want)
	}
}

func TestPrivateHost(t *testing.T) { // служба работает от SYSTEM и не должна открывать местные адреса
	for _, h := range []string{"127.0.0.1", "0.0.0.0", "::1", "::", "::ffff:127.0.0.1", "192.168.1.1", "169.254.1.1", "fe80::1"} {
		if !privateHost(h) {
			t.Error(h)
		}
	}
	if privateHost("8.8.8.8") || privateHost("example.org") {
		t.Error("внешний адрес")
	}
}

func TestSharpFrames(t *testing.T) { // движение — JPEG, замерший экран — точная копия
	var f sharpFrames
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	for i := range img.Pix {
		img.Pix[i] = byte(i*7) | 0x0f
		if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	same := func() *image.RGBA { c := *img; c.Pix = append([]byte(nil), img.Pix...); return &c }
	if b := f.encode(same()); http.DetectContentType(b) != "image/jpeg" {
		t.Fatal("новый кадр не JPEG")
	}
	b := f.encode(same())
	got, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 32; y++ {
		for x := 0; x < 64; x++ {
			if r, g, bl, _ := got.At(x, y).RGBA(); byte(r>>8) != img.RGBAAt(x, y).R || byte(g>>8) != img.RGBAAt(x, y).G || byte(bl>>8) != img.RGBAAt(x, y).B {
				t.Fatal("кадр без потерь отличается")
			}
		}
	}
	img.Pix[0] ^= 0xff
	if b := f.encode(same()); http.DetectContentType(b) != "image/jpeg" {
		t.Fatal("изменившийся кадр не JPEG")
	}
}

// stubbornAgent отвечает, что программа не закрылась: спрашивает о сохранении.
type stubbornAgent struct{ c *Client }

func (a stubbornAgent) send(m Msg) error {
	if m.Cmd != nil {
		go func() {
			a.c.mu.Lock()
			defer a.c.mu.Unlock()
			a.c.acks[m.Cmd.ID] <- Ack{Status: stPartial}
		}()
	}
	return nil
}

func TestCloseForced(t *testing.T) { // приказ преподавателя сильнее вопроса «сохранить?»
	cmd := exec.Command("ping", "-n", "60", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	c := newClient(t.TempDir(), ClientCfg{})
	c.agent = stubbornAgent{c}
	pid := uint32(cmd.Process.Pid)
	c.apps.procs[pid] = &proc{names: []string{"ping.exe"}}
	if a := c.closePids([]uint32{pid}, false); a.Status != stPartial {
		t.Fatal("без приказа программу не убивают", a)
	}
	if a := c.closePids([]uint32{pid}, true); a.Status != stApplied {
		t.Fatal(a)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("программа жива")
	}
}
