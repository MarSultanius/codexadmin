#!/usr/bin/env bash
# Две программы для Windows 7, 8.1, 10 и 11, 32 и 64 бита: сборка 32-битная, Go 1.20 — последний с поддержкой Windows 7.
set -e
cd "$(dirname "$0")"
export GOTOOLCHAIN=go1.20.14 GOARCH=386 GOOS=windows CGO_ENABLED=0
mkdir -p dist
go build -trimpath -ldflags "-s -w -H windowsgui -X main.role=teacher" -o dist/KlassTeacher.exe .
go build -trimpath -ldflags "-s -w -X main.role=student" -o dist/KlassStudent.exe .
go build -o dist/klass.exe . # для tools/check_live.py
go build -ldflags "-H windowsgui" -o dist/testwin.exe ./tools/testwin
(cd dist && sha256sum KlassTeacher.exe KlassStudent.exe | tee SHA256.txt)
