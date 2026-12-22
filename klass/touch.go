package main

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Сенсорный экран перехватить нельзя: касания идут мимо перехвата мыши.
// Поэтому на время «Только учитель» служба выключает само устройство касаний штатной командой Windows 10 и 11.

func touchFile(dir string) string { return filepath.Join(dir, "touch.txt") }

// powershell запускает 64-битную версию: 32-битной Windows не даёт менять устройства.
func powershell(script string) (string, error) {
	p := filepath.Join(os.Getenv("SystemRoot"), "Sysnative", "WindowsPowerShell", "v1.0", "powershell.exe")
	if !fileExists(p) {
		p = filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	}
	out, err := hidden(p, "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference='Stop';[Console]::OutputEncoding=[Text.Encoding]::UTF8;"+script).Output()
	return strings.TrimSpace(string(out)), err
}

func psList(ids []string) string {
	q := make([]string, len(ids))
	for i, s := range ids {
		q[i] = "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return strings.Join(q, ",")
}

const touchFind = `(Get-PnpDevice -PresentOnly -Class HIDClass | Where-Object { $_.Status -eq 'OK' -and $_.HardwareID -contains 'HID_DEVICE_UP:000D_U:0004' }).InstanceId`

func (c *Client) touchOff() error {
	c.touchMu.Lock()
	defer c.touchMu.Unlock()
	if !c.cfg.Net {
		return errors.New("в режиме разработки устройства не меняются")
	}
	out, err := powershell(touchFind)
	ids := strings.Fields(strings.ReplaceAll(out, "\r", ""))
	if err != nil || len(ids) == 0 {
		return errors.New("сенсорный экран не удалось найти")
	}
	// Сначала запись, потом выключение: после сбоя служба включит экран сама.
	if err = writeFile(touchFile(c.dir), []byte(strings.Join(ids, "\n"))); err != nil {
		return err
	}
	if _, err = powershell("Disable-PnpDevice -Confirm:$false -InstanceId " + psList(ids)); err != nil {
		return errors.New("Windows не выключила сенсорный экран")
	}
	return nil
}

func touchOn(dir string) error {
	b, err := os.ReadFile(touchFile(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = powershell("Enable-PnpDevice -Confirm:$false -InstanceId " + psList(strings.Split(string(b), "\n"))); err != nil {
		return err
	}
	return os.Remove(touchFile(dir))
}

// syncTouch возвращает касания, когда управление закончилось по любой причине.
func (c *Client) syncTouch() {
	c.mu.Lock()
	keep := c.ainfo.Control == "exclusive" || time.Now().Before(c.touchHold)
	c.mu.Unlock()
	if keep || !fileExists(touchFile(c.dir)) {
		return
	}
	c.touchMu.Lock()
	defer c.touchMu.Unlock()
	if err := touchOn(c.dir); err != nil {
		log.Println("сенсорный экран:", err)
	}
}
