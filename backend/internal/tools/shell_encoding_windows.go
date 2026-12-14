//go:build windows

package tools

import (
	"bytes"
	"io"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	shellEncodingFlushBytes    = 16 * 1024
	shellEncodingMaxPendingCap = shellEncodingFlushBytes * 4
	shellEncodingASCIIScanBack = 64
	windowsCodePageUTF8        = 65001
)

var (
	kernel32DLL            = windows.NewLazySystemDLL("kernel32.dll")
	procGetConsoleOutputCP = kernel32DLL.NewProc("GetConsoleOutputCP")
	procGetOEMCP           = kernel32DLL.NewProc("GetOEMCP")
	procGetACP             = kernel32DLL.NewProc("GetACP")
	procMultiByteToWide    = kernel32DLL.NewProc("MultiByteToWideChar")
)

// shellOutputDecoder 在 Windows 上按行核验终端输出 UTF-8 合法性：
// 合法 UTF-8 行原样透传；非法行按系统控制台/OEM/ANSI 代码页兜底转为 UTF-8，
// 保证内联回执与超长转存文件均为合法 UTF-8 且可被 read_file 直接续读。
type shellOutputDecoder struct {
	target  io.Writer
	pending []byte
	err     error
}

// newShellOutputWriter 在 Windows 下返回带按行 UTF-8 兜底解码的输出写入器及收尾刷新函数。
// 同一实例同时赋给 exec.Cmd.Stdout 与 Stderr 时，由 os/exec 保证串行写入。
func newShellOutputWriter(target io.Writer) (io.Writer, func() error) {
	decoder := &shellOutputDecoder{target: target}
	return decoder, decoder.Flush
}

func (d *shellOutputDecoder) Write(data []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	if len(data) == 0 {
		return 0, nil
	}
	d.pending = append(d.pending, data...)
	for {
		if newline := bytes.IndexByte(d.pending, '\n'); newline >= 0 {
			if err := d.emitChunk(d.pending[:newline+1]); err != nil {
				return 0, err
			}
			d.pending = shiftPendingBytes(d.pending, newline+1)
			continue
		}
		if len(d.pending) < shellEncodingFlushBytes {
			break
		}
		split := safeChunkSplitOffset(d.pending)
		if err := d.emitChunk(d.pending[:split]); err != nil {
			return 0, err
		}
		d.pending = shiftPendingBytes(d.pending, split)
	}
	return len(data), nil
}

// Flush 将命令结束时残留的最后一段无换行输出刷入底层写入器。
func (d *shellOutputDecoder) Flush() error {
	if d.err != nil {
		return d.err
	}
	if len(d.pending) == 0 {
		return nil
	}
	err := d.emitChunk(d.pending)
	d.pending = nil
	return err
}

func (d *shellOutputDecoder) emitChunk(chunk []byte) error {
	if len(chunk) == 0 {
		return nil
	}
	if utf8.Valid(chunk) {
		_, err := d.target.Write(chunk)
		d.err = err
		return err
	}
	decoded := decodeWindowsFallbackUTF8(chunk)
	_, err := io.WriteString(d.target, decoded)
	d.err = err
	return err
}

func shiftPendingBytes(pending []byte, consumed int) []byte {
	if consumed >= len(pending) {
		if cap(pending) > shellEncodingMaxPendingCap {
			return nil
		}
		return pending[:0]
	}
	remaining := copy(pending, pending[consumed:])
	return pending[:remaining]
}

// safeChunkSplitOffset 在无换行超长输出到达缓冲上限时选择不截断多字节字符的切分边界。
func safeChunkSplitOffset(buf []byte) int {
	// 优先检查尾部最多 UTFMax-1 字节是否为尚未读完的合法 UTF-8 多字节字符前缀。
	minCut := max(len(buf)-(utf8.UTFMax-1), 1)
	for cut := len(buf); cut >= minCut; cut-- {
		if cut < len(buf) && !utf8.RuneStart(buf[cut]) {
			continue
		}
		if utf8.Valid(buf[:cut]) {
			return cut
		}
	}
	// 非 UTF-8 字节流（如 CP936/GBK）优先在靠近尾部的 ASCII 字节后切分，避免劈断双字节汉字。
	scanStart := max(len(buf)-shellEncodingASCIIScanBack, 0)
	for i := len(buf) - 1; i >= scanStart; i-- {
		if buf[i] < utf8.RuneSelf {
			return i + 1
		}
	}
	return len(buf)
}

func decodeWindowsFallbackUTF8(raw []byte) string {
	codePage := fallbackWindowsCodePage()
	if codePage == 0 {
		return strings.ToValidUTF8(string(raw), "\uFFFD")
	}
	if decoded, ok := multiByteToUTF8(codePage, raw); ok {
		return decoded
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD")
}

func fallbackWindowsCodePage() uint32 {
	if cp := callCodePageProc(procGetConsoleOutputCP); cp != 0 && cp != windowsCodePageUTF8 {
		return cp
	}
	if cp := callCodePageProc(procGetOEMCP); cp != 0 && cp != windowsCodePageUTF8 {
		return cp
	}
	if cp := callCodePageProc(procGetACP); cp != 0 && cp != windowsCodePageUTF8 {
		return cp
	}
	return 0
}

func callCodePageProc(proc *windows.LazyProc) uint32 {
	if proc.Find() != nil {
		return 0
	}
	cp, _, _ := proc.Call()
	return uint32(cp)
}

func multiByteToUTF8(codePage uint32, raw []byte) (string, bool) {
	if len(raw) == 0 || procMultiByteToWide.Find() != nil {
		return "", false
	}
	src := unsafe.SliceData(raw)
	needed, _, _ := procMultiByteToWide.Call(
		uintptr(codePage),
		0,
		uintptr(unsafe.Pointer(src)),
		uintptr(len(raw)),
		0,
		0,
	)
	if needed == 0 {
		return "", false
	}
	wide := make([]uint16, int(needed))
	written, _, _ := procMultiByteToWide.Call(
		uintptr(codePage),
		0,
		uintptr(unsafe.Pointer(src)),
		uintptr(len(raw)),
		uintptr(unsafe.Pointer(unsafe.SliceData(wide))),
		needed,
	)
	if written == 0 {
		return "", false
	}
	// 使用 utf16.Decode 而非 windows.UTF16ToString，避免输出中若含 NUL 字节被提前截断。
	return string(utf16.Decode(wide[:int(written)])), true
}
