# Класс

Управление компьютерным классом: один ноутбук преподавателя, восемь ноутбуков учеников, Windows. Сейчас это пилот, в классе ещё не испытан.

- [Техническое задание](ТЗ-Управление-классом.md)
- [Состояние, ограничения и что дальше](klass/PROGRESS.md)
- `klass/` — программа на Go, `klass/ext/` — расширение Edge

## Второй компьютер

Нужны Git и Go 1.22 или новее. Папка должна называться именно так: по ней работает `device-sync.sh`.

```powershell
git clone https://github.com/MarSultanius/codexadmin.git "$HOME\Documents\Codex admin"
```

Затем в Git Bash из этой папки включить проверки для `lane finish` и служебную почту для коммитов:

```bash
mkdir -p .lanes && cp check.sh .lanes/ && git config user.email 50149533+MarSultanius@users.noreply.github.com
```

## Сборка и тесты

```powershell
cd klass; go test ./...; go build -o dist/klass.exe .; go build -ldflags "-H windowsgui" -o dist/klass-teacher.exe .
```

## Правила

- Работа в ветках `claude/*` и `codex/*` через `lane`: они уходят на GitHub сами. `main` отправляется только с согласия владельца.
- Перед уходом: коммит и запись в `klass/PROGRESS.md`. Незакоммиченное на другой компьютер не попадёт.
- Репозиторий публичный: без скриншотов класса, имён, адресов сети, ключей и файлов `*.dat`.
