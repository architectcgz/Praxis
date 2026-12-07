//go:build !windows

package jsonl

import (
	"errors"
	"os"
)

func syncFile(file *os.File) error {
	return file.Sync()
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
