package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Обновление ноутбуков с ноутбука преподавателя. Подпись нужна сверх связи с классом:
// украденный ноутбук преподавателя не сможет запустить на местах чужой код с правами системы.

const (
	updMagic = "KLASSUP1"
	updTail  = 8 + 8 + ed25519.SignatureSize // версия, метка, подпись
)

// updKey — открытая половина ключа выпуска. Закрытая лежит вне репозитория (tools/release).
var updKey = "24b6d27fe74b5fb2ed8e07e6f81e5722f79574cec0476211f4a4ac58a3c78c69"

// studentSigned: сборку без ключа выпуска ноутбуки по сети не примут, предлагать такое обновление незачем.
var studentSigned = func() bool { _, err := openUpdate(studentBin); return err == nil }()

// openUpdate проверяет подпись и возвращает версию программы.
func openUpdate(b []byte) (string, error) {
	key, err := hex.DecodeString(updKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return "", errors.New("нет ключа обновлений")
	}
	n := len(b) - ed25519.SignatureSize
	if len(b) <= updTail || string(b[n-8:n]) != updMagic || !ed25519.Verify(key, b[:n], b[n:]) {
		return "", errors.New("подпись программы не подтверждена")
	}
	return strings.TrimRight(string(b[n-16:n-8]), " "), nil
}

func newer(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(x) || i < len(y); i++ {
		p, q := 0, 0
		if i < len(x) {
			p, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			q, _ = strconv.Atoi(y[i])
		}
		if p != q {
			return p > q
		}
	}
	return false
}

// takeUpdate принимает части новой программы. Файл заменяется только после проверки подписи.
func (c *Client) takeUpdate(a map[string]string) Ack {
	rej := func(s string) Ack { return Ack{Status: stRejected, Reason: s} }
	if !c.cfg.Net {
		return rej("в режиме разработки программа не обновляется")
	}
	b, err := base64.StdEncoding.DecodeString(a["data"])
	off, e2 := strconv.Atoi(a["off"])
	size, e3 := strconv.Atoi(a["size"])
	c.updMu.Lock()
	defer c.updMu.Unlock()
	if off == 0 {
		c.upd = nil
	}
	if err != nil || e2 != nil || e3 != nil || size > 64<<20 || off < 0 || off > len(c.upd) || off+len(b) > size {
		return rej("неверная часть программы")
	}
	if c.upd = append(c.upd[:off], b...); len(c.upd) < size {
		return Ack{Status: stApplied}
	}
	body := c.upd
	c.upd = nil
	v, err := openUpdate(body)
	if err == nil && !newer(v, version) {
		err = fmt.Errorf("на ноутбуке уже версия %s", version)
	}
	if err == nil {
		err = swapExe(studentExe(), body)
	}
	if err != nil {
		return rej(err.Error())
	}
	go func() { // ответ успеет уйти, а Windows сама поднимет службу уже новой версии
		time.Sleep(time.Second)
		c.restoreNet()
		os.Exit(3)
	}()
	return Ack{Status: stApplied, Reason: "версия " + v}
}

// swapExe меняет работающую программу: её файл нельзя перезаписать, но можно переименовать.
func swapExe(exe string, body []byte) error {
	if err := os.WriteFile(exe+".new", body, 0o755); err != nil {
		return err
	}
	os.Remove(exe + ".tries")
	if err := os.Remove(exe + ".old"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(exe, exe+".old"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(exe+".new", exe); err != nil {
		os.Rename(exe+".old", exe)
		return err
	}
	return nil
}

// guardUpdate считает запуски новой версии. Если она трижды не доработала до связи, возвращается прежняя.
func guardUpdate(exe string) (rolledBack bool) {
	if !fileExists(exe + ".old") {
		return false
	}
	b, _ := os.ReadFile(exe + ".tries")
	n, _ := strconv.Atoi(string(b))
	if n < 3 {
		os.WriteFile(exe+".tries", []byte(strconv.Itoa(n+1)), 0o644)
		return false
	}
	os.Remove(exe + ".bad")
	if os.Rename(exe, exe+".bad") != nil || os.Rename(exe+".old", exe) != nil {
		return false
	}
	os.Remove(exe + ".tries")
	return true
}

// keepUpdate закрепляет новую версию, когда она связалась с преподавателем или проработала минуту.
func (c *Client) keepUpdate(exe string) {
	for i := 0; i < 60; i++ {
		c.mu.Lock()
		on := c.online
		c.mu.Unlock()
		if on {
			break
		}
		time.Sleep(time.Second)
	}
	for _, x := range []string{".tries", ".old", ".bad"} {
		if err := os.Remove(exe + x); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Println("обновление:", err)
		}
	}
}

// ---- сторона преподавателя ----

func (c *Coord) updateSeat(seat int) {
	j := Job{ID: randHex(5), Seat: seat, Name: "Обновление программы", Total: int64(len(studentBin)), State: "идёт"}
	c.job(j)
	a := Ack{Status: stRejected, Reason: "в этой сборке нет программы ученика"}
	for off := 0; off < len(studentBin); {
		end := off + fileChunk
		if end > len(studentBin) {
			end = len(studentBin)
		}
		if a = c.retry(seat, "update", map[string]string{"off": strconv.Itoa(off), "size": strconv.Itoa(len(studentBin)),
			"data": base64.StdEncoding.EncodeToString(studentBin[off:end])}); a.Status != stApplied {
			break
		}
		off = end
		j.Done = int64(end)
		c.job(j)
	}
	if j.State = "готово"; a.Status != stApplied {
		j.State, j.Note = "ошибка", a.Reason
	}
	c.job(j)
	c.log.add(Event{Author: c.who(), Seat: seat, Type: "Обновить программу", Result: a.Status, Reason: j.Note})
}

const codeFile = "klass.txt"

// makeKit кладёт на рабочий стол папку для флешки: программа ученика и код класса рядом с ней.
func (c *Coord) makeKit() (dir, code string, err error) {
	if len(studentBin) == 0 {
		return "", "", errors.New("в этой сборке нет программы ученика")
	}
	if code, err = c.newCode(0, ""); err != nil {
		return
	}
	d, err := desktopDir()
	if err != nil {
		return
	}
	dir = filepath.Join(d, "Класс для учеников")
	if err = writeFile(filepath.Join(dir, "KlassStudent.exe"), studentBin); err == nil {
		err = writeFile(filepath.Join(dir, codeFile), []byte(code))
	}
	return
}

func shaHex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
