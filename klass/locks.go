package main

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Запреты урока через политики Windows: флешки, загрузки, расширения.
// Прежние значения сначала записываются на диск, поэтому вернутся и после внезапного выключения.

type regVal struct {
	Path, Name string
	Str        string // строковое значение; пусто — число Num
	Num        uint32
}

type regOld struct {
	regVal
	Had bool // значение существовало до урока
}

var lockRoot, lockPrefix = registry.LOCAL_MACHINE, "" // в тестах — раздел текущего пользователя

const policies = `SOFTWARE\Policies\`

// Браузеры на Chromium понимают одни и те же политики.
var chromiumKeys = []string{`Google\Chrome`, `Microsoft\Edge`, `YandexBrowser`, `BraveSoftware\Brave`, `Vivaldi`, `Chromium`}

func lockList(l *Lesson, ext string) []regVal {
	var out []regVal
	if l == nil || l.Break {
		return out
	}
	if l.NoUSB {
		out = append(out, regVal{Path: policies + `Microsoft\Windows\RemovableStorageDevices`, Name: "Deny_All", Num: 1},
			regVal{Path: `SYSTEM\CurrentControlSet\Services\USBSTOR`, Name: "Start", Num: 4})
	}
	for _, k := range chromiumKeys {
		if l.NoDown {
			out = append(out, regVal{Path: policies + k, Name: "DownloadRestrictions", Num: 3})
		}
		if l.NoExt { // своё расширение остаётся; номер 9001 не заденет список администратора
			out = append(out, regVal{Path: policies + k + `\ExtensionInstallBlocklist`, Name: "9001", Str: "*"})
			if ext != "" {
				out = append(out, regVal{Path: policies + k + `\ExtensionInstallAllowlist`, Name: "9001", Str: ext})
			}
		}
	}
	if l.NoExt { // Firefox читает политики только при запуске
		out = append(out, regVal{Path: policies + `Mozilla\Firefox\InstallAddonsPermission`, Name: "Default", Num: 0})
	}
	return out
}

func (v regVal) id() string { return v.Path + "|" + v.Name }

func (v regVal) read() (regOld, error) {
	o := regOld{regVal: regVal{Path: v.Path, Name: v.Name}}
	k, err := registry.OpenKey(lockRoot, lockPrefix+v.Path, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	defer k.Close()
	if v.Str != "" {
		o.Str, _, err = k.GetStringValue(v.Name)
	} else {
		var n uint64
		n, _, err = k.GetIntegerValue(v.Name)
		o.Num = uint32(n)
	}
	if errors.Is(err, registry.ErrNotExist) {
		return o, nil
	}
	o.Had = err == nil
	return o, err
}

func (v regVal) write() error {
	if strings.HasPrefix(v.Path, `SYSTEM\`) { // службы нет — не создаём неполную запись
		k, err := registry.OpenKey(lockRoot, lockPrefix+v.Path, registry.QUERY_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		k.Close()
	}
	k, _, err := registry.CreateKey(lockRoot, lockPrefix+v.Path, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if v.Str != "" {
		return k.SetStringValue(v.Name, v.Str)
	}
	return k.SetDWordValue(v.Name, v.Num)
}

func (o regOld) restore() error {
	if o.Had {
		return o.regVal.write()
	}
	k, err := registry.OpenKey(lockRoot, lockPrefix+o.Path, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	err = k.DeleteValue(o.Name)
	k.Close()
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	// Пустой раздел политики браузер показывает как «управляется организацией».
	for p := o.Path; strings.HasPrefix(p, policies); p = p[:strings.LastIndex(p, `\`)] {
		k, err := registry.OpenKey(lockRoot, lockPrefix+p, registry.QUERY_VALUE)
		if err != nil {
			return nil
		}
		i, err := k.Stat()
		k.Close()
		if err != nil || i.SubKeyCount+i.ValueCount > 0 || registry.DeleteKey(lockRoot, lockPrefix+p) != nil {
			return nil
		}
	}
	return nil
}

// setLocks приводит политики к нужному набору. Пустой набор возвращает всё как было.
func setLocks(dir string, want []regVal) (changed bool, err error) {
	file := filepath.Join(dir, "locks.json")
	old := map[string]regOld{}
	if b, e := os.ReadFile(file); e == nil {
		if e = json.Unmarshal(b, &old); e != nil {
			return false, e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return false, e
	}
	need := map[string]bool{}
	fresh := false
	for _, v := range want {
		need[v.id()] = true
		if _, ok := old[v.id()]; !ok {
			o, e := v.read()
			if e != nil {
				return false, e
			}
			old[v.id()], fresh = o, true
		}
	}
	save := func() error {
		if len(old) == 0 {
			if e := os.Remove(file); e != nil && !errors.Is(e, os.ErrNotExist) {
				return e
			}
			return nil
		}
		b, _ := json.Marshal(old)
		return writeFile(file, b)
	}
	if fresh {
		if err = save(); err != nil {
			return false, err
		}
	}
	for _, v := range want {
		if now, e := v.read(); e == nil && now.Had && now.Num == v.Num && now.Str == v.Str {
			continue
		}
		if err = v.write(); err != nil {
			return changed, err
		}
		changed = true
	}
	drop := false
	for id, o := range old {
		if need[id] {
			continue
		}
		if err = o.restore(); err != nil {
			return changed, err
		}
		delete(old, id)
		drop = true
	}
	if drop {
		changed, err = true, save()
	}
	return
}

// refreshPolicy просит Windows и браузеры перечитать политики без перезагрузки.
func refreshPolicy() { call(windows.NewLazySystemDLL("userenv.dll"), "RefreshPolicyEx", 1, 1) }

func restoreLocks(dir string) error {
	ch, err := setLocks(dir, nil)
	if ch {
		refreshPolicy()
	}
	return err
}

func (c *Client) syncLocks() {
	if !c.cfg.Net {
		return
	}
	c.mu.Lock()
	want := lockList(c.pol.Lesson, c.cfg.ExtID)
	c.mu.Unlock()
	ch, err := setLocks(c.dir, want)
	msg := ""
	if err != nil {
		log.Println("политики:", err)
		msg = "Windows не приняла запрет флешек, загрузок или расширений."
	}
	if ch {
		refreshPolicy()
	}
	c.mu.Lock()
	c.lockErr = msg
	c.mu.Unlock()
}

// openDrives — съёмные диски, которые ученик сейчас может прочитать.
func openDrives() []string {
	call(k32, "SetErrorMode", 1)
	out, mask := []string{}, call(k32, "GetLogicalDrives")
	for i := 0; i < 26; i++ {
		root := string(rune('A'+i)) + `:\`
		if mask>>i&1 == 0 || call(k32, "GetDriveTypeW", u16(root)) != 2 {
			continue
		}
		if f, err := os.Open(root); err == nil {
			_, err = f.Readdirnames(1)
			f.Close()
			if err == nil || err.Error() == "EOF" {
				out = append(out, root[:2])
			}
		}
	}
	return out
}
