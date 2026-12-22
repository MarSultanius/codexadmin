#!/usr/bin/env bash
# Проверки перед слиянием (lane finish).
set -e
cd klass
export GOTOOLCHAIN=go1.20.14 # новее не работает на Windows 7
go vet ./...
go test ./...
GOARCH=386 go vet .
node --check ext/bg.js
