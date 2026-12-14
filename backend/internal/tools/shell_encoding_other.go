//go:build !windows

package tools

import "io"

// newShellOutputWriter 在非 Windows 平台直接零开销透传终端输出至底层写入器。
func newShellOutputWriter(target io.Writer) (io.Writer, func() error) {
	return target, nil
}
