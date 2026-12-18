//go:build windows

package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// ErrInstanceAlreadyRunning 表示同数据目录下已有另一个常驻实例持有独占锁。
var ErrInstanceAlreadyRunning = errors.New("another praxis instance is already running")

// InstanceLock 持有操作系统级非阻塞独占文件锁，进程退出或调用 Release 后释放。
type InstanceLock struct {
	file *os.File
}

// AcquireInstanceLock 获取独占文件锁，阻止同一数据目录启动多个重复常驻实例。
func AcquireInstanceLock(path string) (*InstanceLock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open instance lock %q: %w", path, err)
	}
	var overlapped windows.Overlapped
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY)
	if err := windows.LockFileEx(windows.Handle(file.Fd()), flags, 0, 1, 0, &overlapped); err != nil {
		_ = file.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrInstanceAlreadyRunning
		}
		return nil, fmt.Errorf("lock instance file %q: %w", path, err)
	}
	return &InstanceLock{file: file}, nil
}

// Release 释放文件锁并关闭句柄，不删除锁文件以避免竞态。
func (l *InstanceLock) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	var overlapped windows.Overlapped
	unlockErr := windows.UnlockFileEx(windows.Handle(l.file.Fd()), 0, 1, 0, &overlapped)
	closeErr := l.file.Close()
	l.file = nil
	if closeErr != nil {
		return closeErr
	}
	return unlockErr
}
