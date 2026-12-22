//go:build kit

package main

import _ "embed"

// studentBin — подписанная KlassStudent.exe внутри программы преподавателя (build.sh).
//
//go:embed dist/student.bin
var studentBin []byte
