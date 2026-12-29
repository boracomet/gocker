//go:build !windows

package config

import "os"

func makeDataDir(dir string) error { return os.MkdirAll(dir, 0o700) }

func secureServiceSettings(string) (bool, error) { return true, nil }
