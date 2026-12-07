//go:build windows

package jsonl

import "os"

func syncFile(file *os.File) error {
	return file.Sync()
}

// Windows 不支持对目录句柄调用 fsync，目录元数据同步按平台约定为空操作。
func syncDir(string) error {
	return nil
}
