#!/usr/bin/env bash
# Проверки перед слиянием (lane finish).
set -e
cd klass
go vet ./...
go test ./...
node --check ext/bg.js
