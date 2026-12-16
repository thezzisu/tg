//go:build !linux

package env

func clientPathMapper() func(string) string { return nil }
