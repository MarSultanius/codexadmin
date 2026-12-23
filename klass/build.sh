#!/usr/bin/env bash
# Две программы для Windows 7, 8.1, 10 и 11, 32 и 64 бита: сборка 32-битная, Go 1.20 — последний с поддержкой Windows 7.
# Программа ученика подписывается ключом ~/.klass/release.key и вкладывается в программу преподавателя.
set -e
cd "$(dirname "$0")"
export GOTOOLCHAIN=go1.20.14 GOARCH=386 GOOS=windows CGO_ENABLED=0
mkdir -p dist
V=$(sed -n 's/^const version = "\(.*\)"/\1/p' client.go)
go build -trimpath -ldflags "-s -w -H windowsgui -X main.role=student" -o dist/KlassStudent.exe . & a=$!
go build -o dist/klass.exe . & b=$! # для tools/check_live.py
go build -ldflags "-H windowsgui" -o dist/testwin.exe ./tools/testwin
go build -o dist/release.exe ./tools/release
wait $a; wait $b
# Без ключа выпуска ноутбуки не примут обновление. Новый ключ молча не создаём.
[ -f ~/.klass/release.key ] && [ "$(dist/release.exe key)" = "$(sed -n 's/^var updKey = "\(.*\)"/\1/p' update.go)" ] || { echo "Стоп: нет ключа выпуска ~/.klass/release.key или он не совпадает с update.go. Собирайте на компьютере, где ключ есть." >&2; exit 1; }
dist/release.exe res dist/KlassStudent.exe "$V" "Класс: ноутбук ученика"
dist/release.exe sign dist/KlassStudent.exe dist/student.bin "$V" && cp dist/student.bin dist/KlassStudent.exe
go build -tags kit -trimpath -ldflags "-s -w -H windowsgui -X main.role=teacher" -o dist/KlassTeacher.exe .
dist/release.exe res dist/KlassTeacher.exe "$V" "Класс: преподаватель"
(cd dist && sha256sum KlassTeacher.exe KlassStudent.exe | tee SHA256.txt)
