package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// Обмен файлами идёт только с папками «Класс\Задания» и «Класс\Сдать» на рабочем столе ученика
// и выполняется с правами ученика, а не службы.
const (
	fileChunk = 256 << 10
	fileMax   = 100 << 20
	filesMax  = 300
)

type FileInfo struct {
	Path string `json:"path"` // относительный, с /
	Size int64  `json:"size"`
	Sha  string `json:"sha"`
}

var reservedName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com\d|lpt\d)(\.|$)`)

// safeRel проверяет путь из сети: без выхода из папки, дисков, потоков и служебных имён.
func safeRel(p string) (string, error) {
	bad := errors.New("недопустимое имя файла")
	if p == "" || len(p) > 200 {
		return "", bad
	}
	for _, s := range strings.Split(p, "/") {
		if s == "" || s == "." || s == ".." || strings.ContainsAny(s, `\:*?"<>|`) || strings.TrimRight(s, ". ") != s || reservedName.MatchString(s) {
			return "", bad
		}
		for _, r := range s {
			if r < 32 {
				return "", bad
			}
		}
	}
	return filepath.FromSlash(p), nil
}

func fileSha(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// keepBoth: прежний файл не перезаписывается. Точно такой же повторно не создаётся.
func keepBoth(p, sha string) (path string, same bool) {
	ext := filepath.Ext(p)
	for i := 1; ; i++ {
		q := p
		if i > 1 {
			q = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(p, ext), i, ext)
		}
		if _, err := os.Lstat(q); errors.Is(err, os.ErrNotExist) {
			return q, false
		}
		if s, err := fileSha(q); err == nil && s == sha {
			return q, true
		}
	}
}

func desktopDir() (string, error) {
	if testDesktop != "" {
		return testDesktop, nil
	}
	return windows.KnownFolderPath(windows.FOLDERID_Desktop, 0)
}

func classDir(sub string) (string, error) {
	d, err := desktopDir()
	if err != nil {
		return "", err
	}
	d = filepath.Join(d, "Класс", sub)
	return d, os.MkdirAll(d, 0o755)
}

var testDesktop = os.Getenv("KLASS_TEST_DESKTOP")

func agentFile(c Cmd) Ack {
	d, st, err := agentFileDo(c)
	if err != nil {
		return Ack{Status: stRejected, Reason: err.Error()}
	}
	return Ack{Status: stApplied, Reason: st, Data: d}
}

func agentFileDo(c Cmd) (json.RawMessage, string, error) {
	a := c.Args
	switch c.Type {
	case "filePut": // части идут по порядку, файл появляется целиком после проверки суммы
		rel, err := safeRel(a["path"])
		if err != nil {
			return nil, "", err
		}
		dir, err := classDir("Задания")
		if err != nil {
			return nil, "", err
		}
		b, err := base64.StdEncoding.DecodeString(a["data"])
		off, e2 := strconv.ParseInt(a["off"], 10, 64)
		size, e3 := strconv.ParseInt(a["size"], 10, 64)
		if err != nil || e2 != nil || e3 != nil || size > fileMax || off < 0 || off+int64(len(b)) > size || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(a["sha"]) {
			return nil, "", errors.New("неверная часть файла")
		}
		part := filepath.Join(dir, "."+a["sha"][:16]+".part")
		fl := os.O_WRONLY | os.O_CREATE
		if off == 0 {
			fl |= os.O_TRUNC
		}
		f, err := os.OpenFile(part, fl, 0o644)
		if err != nil {
			return nil, "", err
		}
		_, err = f.WriteAt(b, off)
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil || off+int64(len(b)) < size {
			return nil, "", err
		}
		if s, err := fileSha(part); err != nil || s != a["sha"] {
			os.Remove(part)
			return nil, "", errors.New("файл повреждён при передаче")
		}
		to := filepath.Join(dir, rel)
		if err = os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return nil, "", err
		}
		to, same := keepBoth(to, a["sha"])
		if same {
			return nil, "", os.Remove(part)
		}
		return nil, "", os.Rename(part, to)
	case "fileList":
		dir, err := classDir("Сдать")
		if err != nil {
			return nil, "", err
		}
		out, total, note := []FileInfo{}, int64(0), ""
		err = filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if err != nil || !e.Type().IsRegular() { // ссылки и точки соединения не читаем
				return err
			}
			i, err := e.Info()
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, p)
			if len(out) >= filesMax || total+i.Size() > fileMax {
				note = "собрано не всё: больше 300 файлов или 100 МБ"
				return nil
			}
			s, err := fileSha(p)
			if err != nil {
				note = "часть файлов открыта в программе и не собрана"
				return nil
			}
			total += i.Size()
			out = append(out, FileInfo{filepath.ToSlash(rel), i.Size(), s})
			return nil
		})
		if err != nil {
			return nil, "", err
		}
		b, _ := json.Marshal(out)
		return b, note, nil
	case "fileGet":
		rel, err := safeRel(a["path"])
		if err != nil {
			return nil, "", err
		}
		dir, err := classDir("Сдать")
		if err != nil {
			return nil, "", err
		}
		p := filepath.Join(dir, rel)
		if i, err := os.Lstat(p); err != nil || !i.Mode().IsRegular() {
			return nil, "", errors.New("файл не найден")
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, "", err
		}
		defer f.Close()
		off, _ := strconv.ParseInt(a["off"], 10, 64)
		b := make([]byte, fileChunk)
		n, err := f.ReadAt(b, off)
		if err != nil && err != io.EOF {
			return nil, "", err
		}
		j, _ := json.Marshal(b[:n])
		return j, "", nil
	}
	return nil, "", errors.New("неизвестная команда")
}

// ---- сторона преподавателя ----

// Job — передача файлов одному месту, видна в окне.
type Job struct {
	ID    string `json:"id"`
	Seat  int    `json:"seat"`
	Name  string `json:"name"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	State string `json:"state"` // идёт | готово | ошибка
	Note  string `json:"note"`
}

func (c *Coord) job(j Job) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.jobs {
		if c.jobs[i].ID == j.ID {
			c.jobs[i] = j
			return
		}
	}
	c.jobs = append(c.jobs, j)
	if len(c.jobs) > 60 {
		c.jobs = c.jobs[len(c.jobs)-60:]
	}
}

// retry переживает короткий обрыв Wi-Fi: та же часть отправляется снова.
func (c *Coord) retry(seat int, typ string, args map[string]string) Ack {
	var a Ack
	for i := 0; i < 6; i++ {
		if a = c.quiet(seat, typ, args); a.Status == stApplied || (a.Status == stRejected && a.Reason != "нет связи" && !strings.HasPrefix(a.Reason, "компонент")) {
			return a
		}
		time.Sleep(2 * time.Second)
	}
	return a
}

func (c *Coord) sendFile(seat int, name string, body []byte) {
	sum := sha256.Sum256(body)
	j := Job{ID: randHex(5), Seat: seat, Name: name, Total: int64(len(body)), State: "идёт"}
	for off := 0; ; {
		c.job(j)
		end := off + fileChunk
		if end > len(body) {
			end = len(body)
		}
		a := c.retry(seat, "filePut", map[string]string{"path": name, "off": strconv.Itoa(off), "size": strconv.Itoa(len(body)),
			"sha": hex.EncodeToString(sum[:]), "data": base64.StdEncoding.EncodeToString(body[off:end])})
		if a.Status != stApplied {
			j.State, j.Note = "ошибка", a.Reason
			break
		}
		if off, j.Done = end, int64(end); end == len(body) {
			j.State = "готово"
			break
		}
	}
	c.job(j)
	c.log.add(Event{Author: c.who(), Seat: seat, Type: "Отправить файл", Result: map[bool]string{true: stApplied, false: stRejected}[j.State == "готово"], Reason: j.Note})
}

func (c *Coord) collect(seat int, dir string) {
	j := Job{ID: randHex(5), Seat: seat, Name: "Сбор работ", State: "идёт"}
	c.job(j)
	err := func() error {
		a := c.retry(seat, "fileList", nil)
		if a.Status != stApplied {
			return errors.New(a.Reason)
		}
		var fs []FileInfo
		if err := json.Unmarshal(a.Data, &fs); err != nil {
			return errors.New("неверный список файлов")
		}
		j.Note = a.Reason
		if len(fs) == 0 {
			j.Note = "папка «Сдать» пуста"
		}
		for _, f := range fs {
			if j.Total += f.Size; f.Size < 0 || j.Total > fileMax || len(fs) > filesMax {
				return errors.New("слишком большой объём")
			}
		}
		for _, f := range fs {
			rel, err := safeRel(f.Path)
			if err != nil {
				return err
			}
			var body []byte
			for int64(len(body)) < f.Size {
				a := c.retry(seat, "fileGet", map[string]string{"path": f.Path, "off": strconv.Itoa(len(body))})
				var b []byte
				if a.Status != stApplied {
					return errors.New(f.Path + ": " + a.Reason)
				}
				if json.Unmarshal(a.Data, &b) != nil || len(b) == 0 {
					return errors.New(f.Path + ": файл изменился во время сбора")
				}
				body = append(body, b...)
				j.Done += int64(len(b))
				c.job(j)
			}
			if s := sha256.Sum256(body); hex.EncodeToString(s[:]) != f.Sha {
				return errors.New(f.Path + ": файл изменился во время сбора, повторите")
			}
			to, same := keepBoth(filepath.Join(dir, fmt.Sprintf("Место %02d", seat), rel), f.Sha)
			if same {
				continue
			}
			if err = writeFile(to, body); err != nil {
				return err
			}
		}
		return nil
	}()
	j.State = "готово"
	res := stApplied
	if err != nil {
		j.State, j.Note, res = "ошибка", err.Error(), stRejected
	}
	c.job(j)
	c.log.add(Event{Author: c.who(), Seat: seat, Type: "Собрать работы", Result: res})
}

var notName = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)

func (c *Coord) collectDir() (string, error) {
	d, err := windows.KnownFolderPath(windows.FOLDERID_Documents, 0)
	if err != nil {
		return "", err
	}
	if testDesktop != "" {
		d = testDesktop
	}
	c.mu.Lock()
	n := c.st.Cfg.Active
	if c.st.Lesson != nil {
		n = strings.TrimSpace(n + " " + c.st.Lesson.Profile)
	}
	c.mu.Unlock()
	if n = strings.Trim(notName.ReplaceAllString(n, " "), ". "); n == "" {
		n = "Без урока"
	}
	return filepath.Join(d, "Работы учеников", time.Now().Format("2006-01-02"), n), nil
}
