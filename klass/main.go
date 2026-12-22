// Klass — управление компьютерным классом. Из одного кода собираются две программы:
// KlassTeacher.exe и KlassStudent.exe, роль задаётся при сборке (build.sh).
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/svc"
)

var role = "dev" // teacher | student | dev

const usage = `Класс ` + version + `

KlassTeacher.exe   окно преподавателя
KlassStudent.exe   установка на ноутбук ученика (двойной щелчок)

Команды KlassStudent.exe от имени администратора:
  release      аварийно снять правила урока
  uninstall    удалить и вернуть прежние настройки
  ext ID       подключить расширение Edge из магазина

Команда KlassTeacher.exe:
  reset-users  забыли пароль: удалить всех преподавателей и создать администратора заново

Для разработки: console, dev-enroll, dev-client (см. tools/check_live.py)`

func main() {
	cmd := map[string]string{"teacher": "console", "student": "setup"}[role]
	args := os.Args[1:]
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	// Программа преподавателя не должна работать службой, а ученическая — открывать консоль учителя.
	if only := map[string]string{"console": "teacher", "allow": "teacher", "reset-users": "teacher", "setup": "student", "service": "student", "agent": "student", "uninstall": "student",
		"release": "student", "ext": "student", "dev-enroll": "dev", "dev-client": "dev"}[cmd]; role != "dev" && only != role {
		cmd = ""
	}
	f := flag.NewFlagSet(cmd, flag.ExitOnError)
	conf, _ := os.UserConfigDir()
	data := f.String("data", filepath.Join(conf, "KlassTeacher"), "папка данных")
	listen := f.String("listen", ":"+coordPort, "адрес для ноутбуков учеников")
	server := f.String("server", "", "адрес преподавателя")
	code := f.String("code", "", "код привязки")
	seat := f.Int("seat", 0, "номер места")
	nobrowser := f.Bool("nobrowser", false, "не открывать окно")
	f.StringVar(&testHosts, "testhosts", "", "куда вести узлы *.test")
	if cmd != "ext" {
		f.Parse(args)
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
		if !*nobrowser {
			firstRun(*data)
		}
		if err = runConsole(*data, *listen, !*nobrowser); err != nil && !*nobrowser {
			message(err.Error())
		}
	case "allow":
		err = allowTeacher()
	case "reset-users":
		var c *Coord
		if c, err = newCoord(*data, ""); err == nil {
			c.st.Users = nil
			err = c.save()
		}
		if err == nil {
			message("Преподаватели удалены. Откройте программу и создайте администратора.")
		} else {
			message(err.Error())
		}
	case "setup":
		err = setupStudent()
	case "uninstall":
		if err = uninstall(); err == nil {
			fmt.Println("Удалено, прежние настройки возвращены.")
		}
	case "release":
		if err = releaseLocal(); err == nil {
			fmt.Println("Правила урока сняты.")
		}
	case "ext":
		if len(args) != 1 || len(args[0]) != 32 {
			err = fmt.Errorf("укажите ID расширения из магазина, 32 буквы")
			break
		}
		err = addExt(args[0])
	case "dev-enroll":
		var cfg *ClientCfg
		if cfg, err = enroll(*server, *code, *seat); err == nil {
			cfg.ExtID = devExtID
			err = saveSecret(filepath.Join(*data, "client.dat"), cfg, false)
		}
	case "dev-client":
		// Режим «только разрешённые программы» здесь видит лишь klasstest*: окна разработчика не закрываются.
		onlyPrefix = "klasstest"
		if _, err = startClient(*data, true, make(chan struct{})); err == nil {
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
