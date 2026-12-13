//go:build ignore

// prepare_ripgrep 按目标平台下载官方 ripgrep 预编译压缩包，严格校验 SHA256 后提取 rg 二进制至构建输出目录。
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	ripgrepVersion  = "16.0.0"
	downloadBaseURL = "https://github.com/BurntSushi/ripgrep/releases/download/" + ripgrepVersion + "/"
	downloadTimeout = 2 * time.Minute
	maxArchiveBytes = 64 << 20
	maxBinaryBytes  = 64 << 20
)

type archiveFormat string

const (
	formatZip   archiveFormat = "zip"
	formatTarGz archiveFormat = "tar.gz"
)

type targetKey struct {
	os   string
	arch string
}

type releaseSpec struct {
	archive    string
	sha256     string
	format     archiveFormat
	binaryName string
}

// 官方发布包与 SHA256 清单（来源：BurntSushi/ripgrep v16.0.0 GitHub Releases *.sha256）。
var releaseSpecs = map[targetKey]releaseSpec{
	{os: "windows", arch: "amd64"}: {
		archive:    "ripgrep-" + ripgrepVersion + "-x86_64-pc-windows-msvc.zip",
		sha256:     "f418ae83e63046a94a7b5f3a44bf3a169f66e689164856ecee02547131c73931",
		format:     formatZip,
		binaryName: "rg.exe",
	},
	{os: "windows", arch: "arm64"}: {
		archive:    "ripgrep-" + ripgrepVersion + "-aarch64-pc-windows-msvc.zip",
		sha256:     "3302ede09745d33ca2b287bf3c6434c54cb35c3b408a7d3a265939961add5a1a",
		format:     formatZip,
		binaryName: "rg.exe",
	},
	{os: "darwin", arch: "amd64"}: {
		archive:    "ripgrep-" + ripgrepVersion + "-x86_64-apple-darwin.tar.gz",
		sha256:     "aa9183b0e0bfac03c5818895ad18b75001c402d230063898abfe5a58cd413caa",
		format:     formatTarGz,
		binaryName: "rg",
	},
	{os: "darwin", arch: "arm64"}: {
		archive:    "ripgrep-" + ripgrepVersion + "-aarch64-apple-darwin.tar.gz",
		sha256:     "5a145656d5067144001bfce6648767fd3254599aa736f1ffdb7fb907760b8ca1",
		format:     formatTarGz,
		binaryName: "rg",
	},
	{os: "linux", arch: "amd64"}: {
		archive:    "ripgrep-" + ripgrepVersion + "-x86_64-unknown-linux-musl.tar.gz",
		sha256:     "54268ab4643c00a290a29b0086066d64b3f56236dd805ec64629a86f9bd29fd0",
		format:     formatTarGz,
		binaryName: "rg",
	},
	{os: "linux", arch: "arm64"}: {
		archive:    "ripgrep-" + ripgrepVersion + "-aarch64-unknown-linux-musl.tar.gz",
		sha256:     "374f1886be881e8e8683d7107278f7af1b6017fda75eb97de71f5783f42b0110",
		format:     formatTarGz,
		binaryName: "rg",
	},
}

func main() {
	targetOS := flag.String("os", runtime.GOOS, "目标操作系统（windows/darwin/linux）")
	targetArch := flag.String("arch", runtime.GOARCH, "目标架构（amd64/arm64）")
	outDir := flag.String("out", "bin", "随包输出目录（与主程序同级）")
	cacheDir := flag.String("cache", filepath.Join(".task", "ripgrep"), "压缩包缓存目录")
	flag.Parse()

	if err := run(*targetOS, *targetArch, *outDir, *cacheDir); err != nil {
		fmt.Fprintf(os.Stderr, "[FAIL] prepare ripgrep: %v\n", err)
		os.Exit(1)
	}
}

func run(targetOS, targetArch, outDir, cacheDir string) error {
	spec, ok := releaseSpecs[targetKey{os: targetOS, arch: targetArch}]
	if !ok {
		return fmt.Errorf("unsupported ripgrep target %s/%s", targetOS, targetArch)
	}
	if strings.TrimSpace(outDir) == "" || strings.TrimSpace(cacheDir) == "" {
		return errors.New("out and cache directories are required")
	}

	archivePath, downloaded, err := ensureArchive(cacheDir, spec)
	if err != nil {
		return err
	}

	binaryPath, extracted, err := ensureBinary(archivePath, cacheDir, outDir, targetOS, spec)
	if err != nil {
		return err
	}

	switch {
	case downloaded:
		fmt.Printf("[PASS] downloaded and installed ripgrep %s (%s/%s) -> %s\n",
			ripgrepVersion, targetOS, targetArch, binaryPath)
	case extracted:
		fmt.Printf("[PASS] installed ripgrep %s (%s/%s) from verified cache -> %s\n",
			ripgrepVersion, targetOS, targetArch, binaryPath)
	default:
		fmt.Printf("[INFO] ripgrep %s (%s/%s) already up to date -> %s\n",
			ripgrepVersion, targetOS, targetArch, binaryPath)
	}
	return nil
}

func ensureArchive(cacheDir string, spec releaseSpec) (string, bool, error) {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", false, fmt.Errorf("create cache directory: %w", err)
	}
	archivePath := filepath.Join(cacheDir, spec.archive)
	if sum, err := fileSHA256(archivePath); err == nil && sum == spec.sha256 {
		return archivePath, false, nil
	}

	url := downloadBaseURL + spec.archive
	fmt.Printf("[INFO] downloading %s\n", url)

	ctx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", false, fmt.Errorf("build download request: %w", err)
	}
	req.Header.Set("User-Agent", "Praxis-Build")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("download %s: %w", spec.archive, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("download %s: unexpected HTTP status %s", spec.archive, resp.Status)
	}

	tmpFile, err := os.CreateTemp(cacheDir, spec.archive+".tmp-*")
	if err != nil {
		return "", false, fmt.Errorf("create archive temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmpFile, hasher), io.LimitReader(resp.Body, maxArchiveBytes+1))
	if err != nil {
		return "", false, fmt.Errorf("write archive %s: %w", spec.archive, err)
	}
	if written == 0 || written > maxArchiveBytes {
		return "", false, fmt.Errorf("archive %s size out of bounds (%d bytes)", spec.archive, written)
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if actualHash != spec.sha256 {
		return "", false, fmt.Errorf(
			"sha256 mismatch for %s: expected %s, got %s",
			spec.archive,
			spec.sha256,
			actualHash,
		)
	}
	if err := tmpFile.Sync(); err != nil {
		return "", false, fmt.Errorf("sync archive temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", false, fmt.Errorf("close archive temp file: %w", err)
	}
	if err := os.Rename(tmpPath, archivePath); err != nil {
		return "", false, fmt.Errorf("commit archive %s: %w", archivePath, err)
	}
	committed = true
	return archivePath, true, nil
}

func ensureBinary(
	archivePath, cacheDir, outDir, targetOS string,
	spec releaseSpec,
) (string, bool, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", false, fmt.Errorf("create output directory: %w", err)
	}

	binaryPath := filepath.Join(outDir, spec.binaryName)
	stampPath := filepath.Join(cacheDir, spec.archive+".binary.sha256")
	if binaryMatchesStamp(binaryPath, stampPath, targetOS) {
		return binaryPath, false, nil
	}

	tmpFile, err := os.CreateTemp(outDir, "."+spec.binaryName+".tmp-*")
	if err != nil {
		return "", false, fmt.Errorf("create binary temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	var binaryHash string
	switch spec.format {
	case formatZip:
		binaryHash, err = extractZipBinary(archivePath, spec.binaryName, tmpFile)
	case formatTarGz:
		binaryHash, err = extractTarGzBinary(archivePath, spec.binaryName, tmpFile)
	default:
		err = fmt.Errorf("unsupported archive format %q", spec.format)
	}
	if err != nil {
		return "", false, err
	}
	if err := tmpFile.Sync(); err != nil {
		return "", false, fmt.Errorf("sync binary temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return "", false, fmt.Errorf("close binary temp file: %w", err)
	}
	if targetOS != "windows" {
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			return "", false, fmt.Errorf("chmod binary temp file: %w", err)
		}
	}
	if err := os.Rename(tmpPath, binaryPath); err != nil {
		return "", false, fmt.Errorf("install binary %s: %w", binaryPath, err)
	}
	committed = true

	if err := writeAtomicText(cacheDir, stampPath, binaryHash+"\n"); err != nil {
		return "", false, fmt.Errorf("write binary stamp: %w", err)
	}
	return binaryPath, true, nil
}

func binaryMatchesStamp(binaryPath, stampPath, targetOS string) bool {
	raw, err := os.ReadFile(stampPath)
	if err != nil {
		return false
	}
	expected := strings.TrimSpace(string(raw))
	if len(expected) != sha256.Size*2 {
		return false
	}
	info, err := os.Lstat(binaryPath)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS != "windows" && targetOS != "windows" && info.Mode()&0o100 == 0 {
		return false
	}
	actual, err := fileSHA256(binaryPath)
	return err == nil && actual == expected
}

func extractZipBinary(archivePath, binaryName string, dst io.Writer) (string, error) {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return "", fmt.Errorf("open zip archive: %w", err)
	}
	defer func() { _ = reader.Close() }()

	var matched *zip.File
	for _, entry := range reader.File {
		if !isSafeArchiveEntryName(entry.Name, binaryName) || !entry.Mode().IsRegular() {
			continue
		}
		if matched != nil {
			return "", fmt.Errorf("zip archive contains multiple %s entries", binaryName)
		}
		matched = entry
	}
	if matched == nil {
		return "", fmt.Errorf("zip archive does not contain %s", binaryName)
	}

	src, err := matched.Open()
	if err != nil {
		return "", fmt.Errorf("open %s in zip archive: %w", matched.Name, err)
	}
	defer func() { _ = src.Close() }()

	return copyAndHashBinary(dst, src, binaryName)
}

func extractTarGzBinary(archivePath, binaryName string, dst io.Writer) (string, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return "", fmt.Errorf("open tar.gz archive: %w", err)
	}
	defer func() { _ = file.Close() }()

	gz, err := gzip.NewReader(file)
	if err != nil {
		return "", fmt.Errorf("open gzip stream: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	var binaryHash string
	found := false
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read tar entry: %w", err)
		}
		if header.Typeflag != tar.TypeReg || !isSafeArchiveEntryName(header.Name, binaryName) {
			continue
		}
		if found {
			return "", fmt.Errorf("tar.gz archive contains multiple %s entries", binaryName)
		}
		binaryHash, err = copyAndHashBinary(dst, tr, binaryName)
		if err != nil {
			return "", err
		}
		found = true
	}
	if !found {
		return "", fmt.Errorf("tar.gz archive does not contain %s", binaryName)
	}
	return binaryHash, nil
}

func isSafeArchiveEntryName(rawName, binaryName string) bool {
	normalized := strings.ReplaceAll(rawName, "\\", "/")
	if strings.HasPrefix(normalized, "/") {
		return false
	}
	cleaned := path.Clean(normalized)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return false
	}
	return path.Base(cleaned) == binaryName
}

func copyAndHashBinary(dst io.Writer, src io.Reader, binaryName string) (string, error) {
	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(dst, hasher), io.LimitReader(src, maxBinaryBytes+1))
	if err != nil {
		return "", fmt.Errorf("extract %s: %w", binaryName, err)
	}
	if written == 0 || written > maxBinaryBytes {
		return "", fmt.Errorf("extracted %s size out of bounds (%d bytes)", binaryName, written)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func fileSHA256(filePath string) (string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}

	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func writeAtomicText(dir, targetPath, content string) error {
	tmpFile, err := os.CreateTemp(dir, ".stamp.tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.WriteString(tmpFile, content); err != nil {
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	committed = true
	return nil
}
