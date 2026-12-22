package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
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

func TestScenarioUndoExtra(t *testing.T) {
	t.Parallel()
	c := newRig(t).c
	math := *c.st.Cfg.template("Математика")
	math.Allow = []string{"desmos.com"} // сайт задания сильнее категории
	if err := c.start(math, false); err != nil {
		t.Fatal(err)
	}
	open := func(host string) bool {
		p := c.policyFor(1)
		return decideHost(p.webRules(nowMs()), p.active(nowMs()), host, false) == nil
	}
	if open("chatgpt.com") || open("www.photomath.com") || !open("www.desmos.com") || !open("example.org") {
		t.Fatal("категории")
	}
	if err := c.addRule(TRule{Rule: Rule{Kind: "site", Effect: "block", Match: "domain", Target: "example.org"}, Seats: []int{1}}, 0); err != nil {
		t.Fatal(err)
	}
	if open("example.org") {
		t.Fatal("личный запрет")
	}
	ends := c.st.Lesson.Ends
	if err := c.start(*c.st.Cfg.template("Свободный урок"), true); err != nil {
		t.Fatal(err)
	}
	if !open("chatgpt.com") || open("example.org") || c.st.Lesson.Ends != ends {
		t.Fatal("смена сценария должна сохранить время и личные правила")
	}
	if err := c.undoLast(); err != nil || open("chatgpt.com") {
		t.Fatal("отмена", err)
	}
	if c.undoLast() == nil {
		t.Fatal("отменено дважды")
	}
	c.setBreak(true)
	if !open("chatgpt.com") {
		t.Fatal("перемена")
	}
	c.setBreak(false)
	if err := c.extra(2, 10); err != nil || c.policyFor(2).Lesson.Ends != ends+600000 || c.policyFor(1).Lesson.Ends != ends {
		t.Fatal("дополнительное время", err)
	}
}

func TestNetOff(t *testing.T) {
	t.Parallel()
	c := newRig(t).c
	if err := c.start(Template{Name: "Тест", Minutes: 5, NetOff: true, Allow: []string{"example.org"}}, false); err != nil {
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
