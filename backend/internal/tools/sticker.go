package tools

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"praxis/core"
	"praxis/internal/platform"
	"praxis/internal/provider"
	"praxis/internal/toolcore"
)

const (
	maxStickerBytes       = 4 << 20
	stickerDownloadSec    = 20
	recentStickerWindow   = 12
	collectedDirName      = "collected"
	collectedMetaFile     = "metadata.json"
	tgFileScheme          = "tgfile:"
	stickerNeedsReviewCat = "needs_review"
)

var (
	stickerSendSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "category": {
      "type": "string",
      "description": "Category name from Sticker Library (e.g. happy, baka, sigh, sleep, meow, see, like)."
    },
    "mood": {
      "type": "string",
      "description": "Optional short Chinese mood or scene description for semantic sticker matching."
    }
  },
  "required": ["category"],
  "additionalProperties": false
}`)

	stickerSaveSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "source": {
      "type": "string",
      "description": "Image URL (https://...) or Telegram file ref (tgfile:...) from the user's message."
    },
    "category": {
      "type": "string",
      "description": "Short lowercase category slug (e.g. happy, baka, fool, meow, sigh, sleep, like, or collected)."
    },
    "caption": {
      "type": "string",
      "description": "Concise Chinese description of what the sticker expresses and when to use it in chat."
    },
    "tags": {
      "type": "array",
      "items": { "type": "string" },
      "description": "Optional 2-6 short Chinese keywords or visible caption text on the sticker."
    }
  },
  "required": ["source", "category", "caption"],
  "additionalProperties": false
}`)
)

// StickerDeliverFunc 将选中的表情包图片挂入目标房间的本轮出站队列，随本轮回复送达。
type StickerDeliverFunc func(roomID, fileName string, data []byte) error

// TelegramFileFetchFunc 按 Telegram file_id 下载入站图片或表情包字节。
type TelegramFileFetchFunc func(ctx context.Context, fileID string, maxBytes int64) ([]byte, error)

type stickerSendArgs struct {
	Category string `json:"category"`
	Mood     string `json:"mood,omitempty"`
}

type stickerSaveArgs struct {
	Source   string   `json:"source"`
	Category string   `json:"category"`
	Caption  string   `json:"caption"`
	Tags     []string `json:"tags,omitempty"`
}

type stickerCategory struct {
	Name        string
	Description string
	Count       int
}

type stickerEntry struct {
	Path        string
	Category    string
	Caption     string
	VisibleText string
	Tags        []string
}

type collectedMetaRecord struct {
	FileName string   `json:"fileName"`
	Category string   `json:"category"`
	Caption  string   `json:"caption"`
	Tags     []string `json:"tags,omitempty"`
	SavedAt  string   `json:"savedAt"`
}

type semanticPackFile struct {
	Images map[string]struct {
		RelativePath        string   `json:"relative_path"`
		Category            string   `json:"category"`
		CategoryDescription string   `json:"category_description"`
		Caption             string   `json:"caption"`
		Tags                []string `json:"tags"`
		VisibleText         string   `json:"visible_text"`
	} `json:"images"`
}

type manifestPackFile struct {
	Categories map[string]struct {
		Description string `json:"description"`
	} `json:"categories"`
}

// StickerStore 管理本地语义表情包库（支持社区语义包与私聊收藏入库），提供纯 Go 中文语义选图与防复读缓冲。
type StickerStore struct {
	dir     string
	fetcher *safeWebFetcher
	tgFetch TelegramFileFetchFunc

	mu         sync.Mutex
	loaded     bool
	categories []stickerCategory
	entries    []stickerEntry
	recent     []string
}

// NewStickerStore 构造绑定指定 stickers 目录的表情包仓储；目录为空或不存在时平滑退化为零表情状态。
func NewStickerStore(
	dir string,
	proxy provider.Proxy,
	tgFetch TelegramFileFetchFunc,
) *StickerStore {
	return &StickerStore{
		dir:     filepath.Clean(dir),
		fetcher: newSafeWebFetcher(proxy),
		tgFetch: tgFetch,
	}
}

// Reload 在无锁状态下重扫本地表情包目录并原子替换内存索引。
func (s *StickerStore) Reload() error {
	cats, entries, err := scanStickersDir(s.dir)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.categories = cats
	s.entries = entries
	s.loaded = true
	s.mu.Unlock()
	return nil
}

// Stats 返回当前已加载的表情包总数与分类数量。
func (s *StickerStore) Stats() (int, int) {
	s.ensureLoaded()
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries), len(s.categories)
}

// PromptCatalog 渲染供静态系统提示词前缀缓存的确定性分类目录；库为空时返回空串。
func (s *StickerStore) PromptCatalog() string {
	s.ensureLoaded()
	s.mu.Lock()
	cats := slices.Clone(s.categories)
	total := len(s.entries)
	s.mu.Unlock()

	if total == 0 || len(cats) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, cat := range cats {
		if cat.Description != "" {
			fmt.Fprintf(&sb, "- %s (%d): %s\n", cat.Name, cat.Count, cat.Description)
		} else {
			fmt.Fprintf(&sb, "- %s (%d)\n", cat.Name, cat.Count)
		}
	}
	return strings.TrimSpace(sb.String())
}

// Tools 返回绑定本仓储的 sticker_send 与 sticker_save 两个内置工具。
func (s *StickerStore) Tools(deliver StickerDeliverFunc) []toolcore.Tool {
	return []toolcore.Tool{
		s.newSendTool(deliver),
		s.newSaveTool(),
	}
}

func (s *StickerStore) ensureLoaded() {
	s.mu.Lock()
	loaded := s.loaded
	s.mu.Unlock()
	if !loaded {
		_ = s.Reload()
	}
}

func (s *StickerStore) newSendTool(deliver StickerDeliverFunc) toolcore.Tool {
	return toolcore.Function[stickerSendArgs]{
		Name: ToolNameStickerSend,
		Description: "Queue one real image/GIF meme sticker from the local sticker library to accompany your reply. " +
			"Use sparingly when the emotion genuinely fits (at most once per turn).",
		InputSchema:  stickerSendSchema,
		ReadOnly:     false,
		SkipApproval: true,
		ValidateArgs: func(_ context.Context, _ toolcore.Environment, args stickerSendArgs) (stickerSendArgs, error) {
			args.Category = strings.TrimSpace(args.Category)
			args.Mood = strings.TrimSpace(args.Mood)
			if args.Category == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"请提供表情包分类名。",
					errors.New("sticker_send category is required"),
				)
			}
			return args, nil
		},
		DescribeCall: func(args stickerSendArgs) (string, string) {
			if args.Mood != "" {
				return fmt.Sprintf("sticker_send(%s)", args.Category), platform.TruncateRunes(args.Mood, 100)
			}
			return fmt.Sprintf("sticker_send(%s)", args.Category), args.Category
		},
		Execute: func(_ context.Context, env toolcore.Environment, args stickerSendArgs) (toolcore.ToolResult, error) {
			if deliver == nil {
				return toolcore.ToolResult{}, core.NewError(
					core.ErrInternal,
					"当前渠道未启用表情包发送回调。",
					errors.New("sticker delivery callback is nil"),
				)
			}
			entry, data, err := s.pick(args.Category, args.Mood)
			if err != nil {
				return toolcore.ToolResult{}, err
			}
			if err := deliver(env.RoomID, filepath.Base(entry.Path), data); err != nil {
				return toolcore.ToolResult{}, core.NewError(
					core.ErrInternal,
					"表情包入队发送失败。",
					fmt.Errorf("queue sticker for room %q: %w", env.RoomID, err),
				)
			}
			return jsonResult(struct {
				OK          bool   `json:"ok"`
				Category    string `json:"category"`
				VisibleText string `json:"visibleText,omitempty"`
				Caption     string `json:"caption,omitempty"`
			}{
				OK:          true,
				Category:    entry.Category,
				VisibleText: entry.VisibleText,
				Caption:     platform.TruncateRunes(entry.Caption, 120),
			})
		},
	}
}

func (s *StickerStore) newSaveTool() toolcore.Tool {
	return toolcore.Function[stickerSaveArgs]{
		Name: ToolNameStickerSave,
		Description: "Collect an image/GIF sticker shared by the owner in private chat into the local sticker " +
			"library with a category, Chinese semantic caption, and tags for future replies.",
		InputSchema:  stickerSaveSchema,
		ReadOnly:     false,
		SkipApproval: true,
		ValidateArgs: func(
			ctx context.Context,
			env toolcore.Environment,
			args stickerSaveArgs,
		) (stickerSaveArgs, error) {
			if env.RoomKind != core.RoomC2C {
				return args, core.NewError(
					core.ErrUnauthorized,
					"仅允许在主人私聊中收藏表情包。",
					errors.New("sticker_save is restricted to c2c private chat"),
				)
			}
			args.Source = strings.TrimSpace(args.Source)
			args.Category = normalizeStickerCategory(args.Category)
			args.Caption = strings.TrimSpace(args.Caption)
			if args.Source == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"请提供待收藏图片的 URL 或 Telegram 文件标识。",
					errors.New("sticker_save source is required"),
				)
			}
			if args.Caption == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"请提供该表情包的中文语义描述。",
					errors.New("sticker_save caption is required"),
				)
			}
			if !strings.HasPrefix(args.Source, tgFileScheme) {
				parsed, err := validatePublicTargetURL(ctx, args.Source)
				if err != nil {
					return args, err
				}
				args.Source = parsed.String()
			}
			cleanTags := make([]string, 0, len(args.Tags))
			for _, tag := range args.Tags {
				if trimmed := strings.TrimSpace(tag); trimmed != "" {
					cleanTags = append(cleanTags, trimmed)
				}
			}
			args.Tags = cleanTags
			return args, nil
		},
		DescribeCall: func(args stickerSaveArgs) (string, string) {
			return fmt.Sprintf("sticker_save(%s)", args.Category), platform.TruncateRunes(args.Caption, 100)
		},
		Execute: func(ctx context.Context, _ toolcore.Environment, args stickerSaveArgs) (toolcore.ToolResult, error) {
			entry, err := s.save(ctx, args.Source, args.Category, args.Caption, args.Tags)
			if err != nil {
				return toolcore.ToolResult{}, err
			}
			total, cats := s.Stats()
			return jsonResult(struct {
				OK         bool   `json:"ok"`
				Category   string `json:"category"`
				FileName   string `json:"fileName"`
				TotalCount int    `json:"totalCount"`
				Categories int    `json:"categories"`
			}{
				OK:         true,
				Category:   entry.Category,
				FileName:   filepath.Base(entry.Path),
				TotalCount: total,
				Categories: cats,
			})
		},
	}
}

func (s *StickerStore) pick(category, mood string) (stickerEntry, []byte, error) {
	s.ensureLoaded()
	s.mu.Lock()
	entries := slices.Clone(s.entries)
	recentSet := make(map[string]struct{}, len(s.recent))
	for _, p := range s.recent {
		recentSet[p] = struct{}{}
	}
	s.mu.Unlock()

	if len(entries) == 0 {
		return stickerEntry{}, nil, core.NewError(
			core.ErrNotFound,
			"本地表情包目录为空，请先放入表情包或从聊天中收藏。",
			errors.New("sticker library is empty"),
		)
	}

	wantCat := strings.ToLower(strings.TrimSpace(category))
	pool := make([]stickerEntry, 0, len(entries))
	for _, e := range entries {
		if strings.ToLower(e.Category) == wantCat {
			pool = append(pool, e)
		}
	}
	if len(pool) == 0 {
		pool = entries
	}

	chosen := selectBestSticker(pool, mood, recentSet)
	data, err := readBoundedImageFile(chosen.Path, maxStickerBytes)
	if err != nil {
		return stickerEntry{}, nil, core.NewError(
			core.ErrInternal,
			"读取本地表情包文件失败。",
			fmt.Errorf("read sticker %q: %w", chosen.Path, err),
		)
	}

	s.mu.Lock()
	s.recordRecentLocked(chosen.Path)
	s.mu.Unlock()
	return chosen, data, nil
}

func (s *StickerStore) recordRecentLocked(path string) {
	if idx := slices.Index(s.recent, path); idx >= 0 {
		s.recent = slices.Delete(s.recent, idx, idx+1)
	}
	s.recent = append(s.recent, path)
	if len(s.recent) > recentStickerWindow {
		s.recent = s.recent[len(s.recent)-recentStickerWindow:]
	}
}

func (s *StickerStore) save(
	ctx context.Context,
	source string,
	category string,
	caption string,
	tags []string,
) (stickerEntry, error) {
	data, err := s.downloadSource(ctx, source)
	if err != nil {
		return stickerEntry{}, err
	}
	ext, ok := detectStickerExt(data)
	if !ok {
		return stickerEntry{}, core.NewError(
			core.ErrInvalidInput,
			"目标附件不是受支持的图片或 GIF 表情格式（仅支持 JPG/PNG/GIF/WEBP）。",
			fmt.Errorf("unsupported sticker mime %q", http.DetectContentType(data)),
		)
	}

	collectedDir := filepath.Join(s.dir, collectedDirName)
	if err := os.MkdirAll(collectedDir, 0o700); err != nil {
		return stickerEntry{}, core.NewError(
			core.ErrInternal,
			"创建本地表情包收藏目录失败。",
			fmt.Errorf("create collected stickers dir: %w", err),
		)
	}

	sum := sha256.Sum256(data)
	fileName := hex.EncodeToString(sum[:8]) + ext
	destPath := filepath.Join(collectedDir, fileName)
	if err := writeAtomicBytes(destPath, data); err != nil {
		return stickerEntry{}, core.NewError(
			core.ErrInternal,
			"保存表情包文件失败。",
			fmt.Errorf("write sticker file %q: %w", destPath, err),
		)
	}

	metaPath := filepath.Join(collectedDir, collectedMetaFile)
	s.mu.Lock()
	records := loadCollectedMeta(metaPath)
	records[fileName] = collectedMetaRecord{
		FileName: fileName,
		Category: category,
		Caption:  caption,
		Tags:     tags,
		SavedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	encoded, marshalErr := json.MarshalIndent(records, "", "  ")
	if marshalErr == nil {
		marshalErr = writeAtomicBytes(metaPath, encoded)
	}
	s.mu.Unlock()
	if marshalErr != nil {
		return stickerEntry{}, core.NewError(
			core.ErrInternal,
			"更新收藏表情包索引失败。",
			fmt.Errorf("update collected sticker metadata: %w", marshalErr),
		)
	}

	_ = s.Reload()
	return stickerEntry{
		Path:     destPath,
		Category: category,
		Caption:  caption,
		Tags:     tags,
	}, nil
}

func (s *StickerStore) downloadSource(ctx context.Context, source string) ([]byte, error) {
	if fileID, isTG := strings.CutPrefix(source, tgFileScheme); isTG {
		if s.tgFetch == nil {
			return nil, core.NewError(
				core.ErrInvalidInput,
				"当前未启用 Telegram 通道，无法拉取 Telegram 文件。",
				errors.New("telegram file fetcher is nil"),
			)
		}
		data, err := s.tgFetch(ctx, fileID, maxStickerBytes)
		if err != nil {
			return nil, core.NewError(
				core.ErrUpstream,
				"拉取 Telegram 表情图片失败。",
				fmt.Errorf("download telegram sticker %q: %w", fileID, err),
			)
		}
		return data, nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, stickerDownloadSec*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, source, nil)
	if err != nil {
		return nil, core.NewError(
			core.ErrInvalidInput,
			"图片地址格式无效。",
			fmt.Errorf("build sticker download request: %w", err),
		)
	}
	req.Header.Set("User-Agent", webFetchUserAgent)
	resp, err := s.fetcher.client.Do(req)
	if err != nil {
		return nil, core.NewError(
			core.ErrUpstream,
			"下载图片失败，请检查网络或链接有效性。",
			fmt.Errorf("download sticker url: %w", err),
		)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, core.NewError(
			core.ErrUpstream,
			fmt.Sprintf("下载图片失败（HTTP %d）。", resp.StatusCode),
			fmt.Errorf("sticker url returned HTTP %d", resp.StatusCode),
		)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxStickerBytes+1))
	if err != nil {
		return nil, core.NewError(
			core.ErrUpstream,
			"读取图片数据失败。",
			fmt.Errorf("read sticker body: %w", err),
		)
	}
	if len(data) == 0 {
		return nil, core.NewError(core.ErrInvalidInput, "图片内容为空。", errors.New("empty sticker body"))
	}
	if len(data) > maxStickerBytes {
		return nil, core.NewError(
			core.ErrInvalidInput,
			"图片体积超过 4 MiB 上限，无法收藏为表情包。",
			fmt.Errorf("sticker body exceeds %d bytes", maxStickerBytes),
		)
	}
	return data, nil
}

func scanStickersDir(root string) ([]stickerCategory, []stickerEntry, error) {
	info, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("stat stickers dir %q: %w", root, err)
	}
	if !info.IsDir() || platform.IsLinkMode(info.Mode()) {
		return nil, nil, nil
	}

	catDescs := make(map[string]string)
	byPath := make(map[string]stickerEntry)

	// 1. 扫描根目录本身作为语义包（若存在 manifest.json / memes_data.json / semantic_metadata.json）。
	scanSemanticPack(root, catDescs, byPath)

	// 2. 扫描子目录：支持多套语义包目录、collected/ 收藏目录与平铺分类目录。
	children, err := os.ReadDir(root)
	if err != nil {
		return nil, nil, fmt.Errorf("read stickers dir %q: %w", root, err)
	}
	for _, child := range children {
		if !child.IsDir() || platform.IsLinkMode(child.Type()) {
			continue
		}
		name := child.Name()
		subDir := filepath.Join(root, name)
		switch {
		case name == collectedDirName:
			scanCollectedDir(subDir, catDescs, byPath)
		case name == "memes" || strings.EqualFold(name, stickerNeedsReviewCat):
			// memes/ 已在根目录包扫描中处理，needs_review 跳过。
		case looksLikePackDir(subDir):
			scanSemanticPack(subDir, catDescs, byPath)
		default:
			scanFlatCategoryDir(subDir, name, byPath)
		}
	}

	counts := make(map[string]int)
	entries := make([]stickerEntry, 0, len(byPath))
	for _, e := range byPath {
		if strings.EqualFold(e.Category, stickerNeedsReviewCat) {
			continue
		}
		entries = append(entries, e)
		counts[e.Category]++
	}
	slices.SortFunc(entries, func(a, b stickerEntry) int {
		if c := cmp.Compare(a.Category, b.Category); c != 0 {
			return c
		}
		return cmp.Compare(a.Path, b.Path)
	})

	cats := make([]stickerCategory, 0, len(counts))
	for name, cnt := range counts {
		cats = append(cats, stickerCategory{
			Name:        name,
			Description: catDescs[name],
			Count:       cnt,
		})
	}
	slices.SortFunc(cats, func(a, b stickerCategory) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return cats, entries, nil
}

func looksLikePackDir(dir string) bool {
	for _, marker := range []string{"semantic_metadata.json", "memes_data.json", "manifest.json", "memes"} {
		if _, err := os.Lstat(filepath.Join(dir, marker)); err == nil {
			return true
		}
	}
	return false
}

func scanSemanticPack(packDir string, catDescs map[string]string, byPath map[string]stickerEntry) {
	if raw, err := readJSONStripBOM(filepath.Join(packDir, "memes_data.json")); err == nil {
		var mapping map[string]string
		if json.Unmarshal(raw, &mapping) == nil {
			for cat, desc := range mapping {
				norm := normalizeStickerCategory(cat)
				if norm == stickerNeedsReviewCat {
					continue
				}
				if trimmed := strings.TrimSpace(desc); trimmed != "" && catDescs[norm] == "" {
					catDescs[norm] = trimmed
				}
			}
		}
	}
	if raw, err := readJSONStripBOM(filepath.Join(packDir, "manifest.json")); err == nil {
		var mf manifestPackFile
		if json.Unmarshal(raw, &mf) == nil {
			for cat, meta := range mf.Categories {
				norm := normalizeStickerCategory(cat)
				if norm == stickerNeedsReviewCat {
					continue
				}
				if trimmed := strings.TrimSpace(meta.Description); trimmed != "" && catDescs[norm] == "" {
					catDescs[norm] = trimmed
				}
			}
		}
	}

	if raw, err := readJSONStripBOM(filepath.Join(packDir, "semantic_metadata.json")); err == nil {
		var sem semanticPackFile
		if json.Unmarshal(raw, &sem) == nil {
			for _, img := range sem.Images {
				cat := normalizeStickerCategory(img.Category)
				if cat == stickerNeedsReviewCat {
					continue
				}
				rel := filepath.FromSlash(strings.TrimSpace(img.RelativePath))
				if rel == "" {
					continue
				}
				absPath := filepath.Clean(filepath.Join(packDir, rel))
				if !platform.IsWithinRoot(packDir, absPath) || !isRegularStickerImage(absPath) {
					continue
				}
				if desc := strings.TrimSpace(img.CategoryDescription); desc != "" && catDescs[cat] == "" {
					catDescs[cat] = desc
				}
				byPath[absPath] = stickerEntry{
					Path:        absPath,
					Category:    cat,
					Caption:     strings.TrimSpace(img.Caption),
					VisibleText: strings.TrimSpace(img.VisibleText),
					Tags:        img.Tags,
				}
			}
		}
	}

	memesDir := filepath.Join(packDir, "memes")
	subDirs, err := os.ReadDir(memesDir)
	if err != nil {
		return
	}
	for _, sub := range subDirs {
		if !sub.IsDir() || platform.IsLinkMode(sub.Type()) {
			continue
		}
		cat := normalizeStickerCategory(sub.Name())
		if cat == stickerNeedsReviewCat {
			continue
		}
		scanFlatCategoryDir(filepath.Join(memesDir, sub.Name()), cat, byPath)
	}
}

func scanCollectedDir(dir string, catDescs map[string]string, byPath map[string]stickerEntry) {
	records := loadCollectedMeta(filepath.Join(dir, collectedMetaFile))
	files, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, f := range files {
		if f.IsDir() || platform.IsLinkMode(f.Type()) {
			continue
		}
		absPath := filepath.Join(dir, f.Name())
		if !isSupportedStickerExt(filepath.Ext(f.Name())) {
			continue
		}
		rec := records[f.Name()]
		cat := normalizeStickerCategory(rec.Category)
		if cat == "" {
			cat = collectedDirName
		}
		if cat == collectedDirName && catDescs[cat] == "" {
			catDescs[cat] = "私聊中收藏的专属表情包"
		}
		byPath[absPath] = stickerEntry{
			Path:     absPath,
			Category: cat,
			Caption:  strings.TrimSpace(rec.Caption),
			Tags:     rec.Tags,
		}
	}
}

func scanFlatCategoryDir(dir, rawCat string, byPath map[string]stickerEntry) {
	cat := normalizeStickerCategory(rawCat)
	if cat == "" || cat == stickerNeedsReviewCat {
		return
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, f := range files {
		if f.IsDir() || platform.IsLinkMode(f.Type()) {
			continue
		}
		if !isSupportedStickerExt(filepath.Ext(f.Name())) {
			continue
		}
		absPath := filepath.Join(dir, f.Name())
		if _, exists := byPath[absPath]; exists {
			continue
		}
		stem := strings.TrimSuffix(f.Name(), filepath.Ext(f.Name()))
		byPath[absPath] = stickerEntry{
			Path:     absPath,
			Category: cat,
			Caption:  stem,
		}
	}
}

func selectBestSticker(
	pool []stickerEntry,
	mood string,
	recentSet map[string]struct{},
) stickerEntry {
	mood = strings.TrimSpace(mood)
	if mood == "" {
		fresh := make([]stickerEntry, 0, len(pool))
		for _, e := range pool {
			if _, used := recentSet[e.Path]; !used {
				fresh = append(fresh, e)
			}
		}
		if len(fresh) > 0 {
			return fresh[rand.IntN(len(fresh))]
		}
		return pool[rand.IntN(len(pool))]
	}

	tokens := extractMoodTokens(mood)
	type scored struct {
		entry stickerEntry
		score float64
	}
	ranked := make([]scored, 0, len(pool))
	bestScore := -1.0
	for _, e := range pool {
		sc := scoreStickerMood(e, mood, tokens)
		if _, used := recentSet[e.Path]; used {
			sc *= 0.35
		}
		if sc > bestScore {
			bestScore = sc
		}
		ranked = append(ranked, scored{entry: e, score: sc})
	}
	if bestScore <= 0 {
		return selectBestSticker(pool, "", recentSet)
	}

	threshold := bestScore * 0.8
	top := make([]stickerEntry, 0, 5)
	for _, item := range ranked {
		if item.score >= threshold {
			top = append(top, item.entry)
		}
	}
	if len(top) == 0 {
		return pool[0]
	}
	return top[rand.IntN(len(top))]
}

func scoreStickerMood(entry stickerEntry, rawMood string, moodTokens []string) float64 {
	lowerMood := strings.ToLower(rawMood)
	score := 0.0
	if vt := strings.ToLower(entry.VisibleText); vt != "" {
		if strings.Contains(lowerMood, vt) || strings.Contains(vt, lowerMood) {
			score += 6.0
		}
	}
	for _, tag := range entry.Tags {
		lt := strings.ToLower(strings.TrimSpace(tag))
		if lt == "" || strings.HasPrefix(lt, "category:") {
			continue
		}
		if strings.Contains(lowerMood, lt) || strings.Contains(lt, lowerMood) {
			score += 4.0
		}
	}
	if len(moodTokens) == 0 {
		return score
	}
	var doc strings.Builder
	doc.WriteString(strings.ToLower(entry.VisibleText))
	doc.WriteByte(' ')
	for _, tag := range entry.Tags {
		doc.WriteString(strings.ToLower(tag))
		doc.WriteByte(' ')
	}
	doc.WriteString(strings.ToLower(entry.Caption))
	corpus := doc.String()
	for _, tok := range moodTokens {
		if strings.Contains(corpus, tok) {
			score += 1.0
		}
	}
	return score
}

func extractMoodTokens(text string) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(tok string) {
		if tok == "" {
			return
		}
		if _, exists := seen[tok]; !exists {
			seen[tok] = struct{}{}
			out = append(out, tok)
		}
	}

	var asciiBuf strings.Builder
	var cjkRunes []rune
	flushASCII := func() {
		if asciiBuf.Len() >= 2 {
			add(strings.ToLower(asciiBuf.String()))
		}
		asciiBuf.Reset()
	}
	flushCJK := func() {
		if len(cjkRunes) == 1 {
			add(string(cjkRunes[0]))
		} else {
			for i := 0; i+1 < len(cjkRunes); i++ {
				add(string(cjkRunes[i : i+2]))
			}
		}
		cjkRunes = cjkRunes[:0]
	}

	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			flushASCII()
			cjkRunes = append(cjkRunes, r)
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			flushCJK()
			asciiBuf.WriteRune(r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return out
}

func loadCollectedMeta(path string) map[string]collectedMetaRecord {
	out := make(map[string]collectedMetaRecord)
	raw, err := readJSONStripBOM(path)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func readJSONStripBOM(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}), nil
}

func isRegularStickerImage(path string) bool {
	if !isSupportedStickerExt(filepath.Ext(path)) {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || info.IsDir() || platform.IsLinkMode(info.Mode()) {
		return false
	}
	return info.Size() > 0 && info.Size() <= maxStickerBytes
}

func isSupportedStickerExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		return true
	default:
		return false
	}
}

func detectStickerExt(data []byte) (string, bool) {
	switch http.DetectContentType(data) {
	case "image/jpeg":
		return ".jpg", true
	case "image/png":
		return ".png", true
	case "image/gif":
		return ".gif", true
	case "image/webp":
		return ".webp", true
	default:
		return "", false
	}
}

func normalizeStickerCategory(raw string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return collectedDirName
	}
	var b strings.Builder
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return collectedDirName
	}
	return b.String()
}

func readBoundedImageFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("sticker file is empty")
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("sticker file exceeds %d bytes", maxBytes)
	}
	return data, nil
}

func writeAtomicBytes(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".sticker-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
