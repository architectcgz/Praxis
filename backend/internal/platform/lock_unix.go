//go:build !windows

package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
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
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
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
	unlockErr := unix.Flock(int(l.file.Fd()), unix.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil
	if closeErr != nil {
		return closeErr
	}
	return unlockErr
}
