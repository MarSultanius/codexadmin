// Package slices — нужная часть стандартного пакета: сборка идёт на Go 1.20, последнем с поддержкой Windows 7.
package slices

import "sort"

func Contains[T comparable](s []T, v T) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
func ContainsFunc[T any](s []T, f func(T) bool) bool {
	for _, x := range s {
		if f(x) {
			return true
		}
	}
	return false
}
func Clone[T any](s []T) []T { return append([]T(nil), s...) }
func DeleteFunc[T any](s []T, del func(T) bool) []T {
	out := s[:0]
	for _, x := range s {
		if !del(x) {
			out = append(out, x)
		}
	}
	return out
}
func Sort[T int | string](s []T) { sort.Slice(s, func(i, j int) bool { return s[i] < s[j] }) }
func Compact[T comparable](s []T) []T {
	out := s[:0]
	for i, x := range s {
		if i == 0 || x != s[i-1] {
			out = append(out, x)
		}
	}
	return out
}
