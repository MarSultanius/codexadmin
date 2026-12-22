package main

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const journalDays = 14

// Event не содержит адресов сайтов, заголовков и кадров.
type Event struct {
	Time   int64  `json:"time"`
	Author string `json:"author,omitempty"`
	Lesson string `json:"lesson,omitempty"`
	Seat   int    `json:"seat,omitempty"`
	Type   string `json:"type"`
	Rule   string `json:"rule,omitempty"`
	Until  int64  `json:"until,omitempty"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

type Journal struct {
	mu  sync.Mutex
	dir string
}

func (j *Journal) add(e Event) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e.Time = nowMs()
	b, _ := json.Marshal(e)
	err := os.MkdirAll(j.dir, 0o700)
	if err == nil {
		var f *os.File
		f, err = os.OpenFile(filepath.Join(j.dir, time.Now().Format("2006-01-02")+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, err = f.Write(append(b, '\n'))
			f.Close()
		}
	}
	if err != nil {
		log.Println("журнал:", err)
	}
}

func (j *Journal) clean(now time.Time) {
	fs, _ := filepath.Glob(filepath.Join(j.dir, "*.jsonl"))
	for _, f := range fs {
		d, err := time.ParseInLocation("2006-01-02", strings.TrimSuffix(filepath.Base(f), ".jsonl"), time.Local)
		if err == nil && d.Before(now.AddDate(0, 0, -journalDays)) {
			os.Remove(f)
		}
	}
}

func (j *Journal) csv() []byte {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := bytes.NewBufferString("\ufeff") // BOM: Excel откроет кириллицу
	w := csv.NewWriter(out)
	w.Comma = ';'
	w.Write([]string{"Время", "Автор", "Урок", "Место", "Действие", "Правило", "Срок", "Результат", "Причина"})
	ts := func(ms int64) string {
		if ms == 0 {
			return ""
		}
		return time.UnixMilli(ms).Format("2006-01-02 15:04:05")
	}
	fs, _ := filepath.Glob(filepath.Join(j.dir, "*.jsonl"))
	for _, f := range fs {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for sc := bufio.NewScanner(bytes.NewReader(b)); sc.Scan(); {
			var e Event
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				row := []string{ts(e.Time), e.Author, e.Lesson, strconv.Itoa(e.Seat), e.Type, e.Rule, ts(e.Until), e.Result, e.Reason}
				for i, s := range row { // Excel не должен исполнить текст как формулу
					if s != "" && strings.ContainsAny(s[:1], "=+-@") {
						row[i] = "'" + s
					}
				}
				w.Write(row)
			}
		}
	}
	w.Flush()
	return out.Bytes()
}
