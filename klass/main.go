// Klass — управление компьютерным классом. Одна программа, роль задаёт команда.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/svc"
)

const usage = `Класс ` + version + `

На ноутбуке преподавателя:
  klass console [-data папка] [-listen :47900]

На ноутбуке ученика, от имени администратора:
  klass install -server ИМЯ-ПК-УЧИТЕЛЯ -seat 3 -student ИМЯ_УЧЕНИКА -code КОД [-ext ID_ИЗ_МАГАЗИНА]
  klass release      аварийно снять правила урока
  klass uninstall    удалить и вернуть прежние настройки

Для разработки, без службы и прав администратора:
  klass dev-enroll -server 127.0.0.1 -seat 1 -code КОД -data папка
  klass dev-client -data папка`

func main() {
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	} else if strings.Contains(strings.ToLower(filepath.Base(os.Args[0])), "teacher") {
		cmd = "console"
	}
	f := flag.NewFlagSet(cmd, flag.ExitOnError)
	conf, _ := os.UserConfigDir()
	data := f.String("data", filepath.Join(conf, "KlassTeacher"), "папка данных")
	listen := f.String("listen", ":"+coordPort, "адрес для ноутбуков учеников")
	server := f.String("server", "", "имя или адрес ноутбука преподавателя")
	code := f.String("code", "", "код привязки")
	student := f.String("student", "", "учебная учётная запись Windows")
	ext := f.String("ext", "", "ID расширения из Edge Add-ons")
	seat := f.Int("seat", 0, "номер места")
	nobrowser := f.Bool("nobrowser", false, "не открывать окно")
	if len(os.Args) > 2 {
		f.Parse(os.Args[2:])
	}
	if *server != "" && !strings.Contains(*server, ":") {
		*server += ":" + coordPort
	}
	var err error
	switch cmd {
	case "agent":
		runAgent()
	case "service":
		if lf, e := os.Create(filepath.Join(clientDir(), "service.log")); e == nil { // журнал только текущего запуска
			log.SetOutput(lf)
		}
		err = svc.Run(svcName, service{})
	case "console":
		err = runConsole(*data, *listen, !*nobrowser)
	case "install":
		if *server == "" || *student == "" || *code == "" || *seat < 1 || *seat > seatCount {
			err = fmt.Errorf("нужны -server, -seat 1–8, -student и -code")
			break
		}
		fmt.Printf("Этот ноутбук станет местом %02d, учётная запись %s. Верно? (да/нет): ", *seat, *student)
		s, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(s)); a != "да" && a != "y" && a != "yes" {
			fmt.Println("Отменено.")
			return
		}
		if err = install(*server, *code, *student, *ext, *seat); err == nil {
			fmt.Println("Готово. Место подключится само после входа ученика.")
		}
	case "uninstall":
		if err = uninstall(); err == nil {
			fmt.Println("Удалено, прежние настройки Edge возвращены.")
		}
	case "release":
		if err = releaseLocal(); err == nil {
			fmt.Println("Правила урока сняты.")
		}
	case "dev-enroll":
		var cfg *ClientCfg
		if cfg, err = enroll(*server, *code, *seat); err == nil {
			cfg.ExtID = devExtID
			err = saveSecret(filepath.Join(*data, "client.dat"), cfg, false)
		}
	case "dev-client":
		if err = startClient(*data, true, make(chan struct{})); err == nil {
			select {}
		}
	default:
		fmt.Println(usage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Ошибка:", err)
		os.Exit(1)
	}
}
