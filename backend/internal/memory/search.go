package memory

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"praxis/core"
)

const (
	bm25K1          = 1.2
	bm25B           = 0.75
	maxSnippetBytes = 400
	maxChunkLines   = 8
)

type searchDoc struct {
	target   string
	line     int
	snippet  string
	termFreq map[string]int
	length   int
}

// Search 在当前作用域可见的全部记忆文件中执行纯 Go 中英文（CJK 双字 + 单字 + ASCII 词项）BM25 排序检索。
func (v *ScopedView) Search(keywords string, limit int) ([]SearchMatch, error) {
	terms := tokenizeSearchKeywords(keywords)
	if len(terms) == 0 {
		return nil, core.NewError(
			core.ErrInvalidInput,
			"请提供有效的检索关键词。",
			errors.New("memory search keywords are required"),
		)
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}

	v.store.mu.Lock()
	files := v.accessibleFilesLocked()
	docs := make([]searchDoc, 0, len(files)*4)
	for _, f := range files {
		data, err := readBoundedFile(f.path)
		if err != nil {
			continue
		}
		docs = append(docs, splitMarkdownChunks(f.canonical, string(data))...)
	}
	v.store.mu.Unlock()

	if len(docs) == 0 {
		return nil, nil
	}

	df := make(map[string]int, len(terms))
	totalLen := 0
	for _, doc := range docs {
		totalLen += doc.length
		for _, term := range terms {
			if doc.termFreq[term] > 0 {
				df[term]++
			}
		}
	}
	avgDL := max(float64(totalLen)/float64(len(docs)), 1.0)
	docCount := float64(len(docs))

	matches := make([]SearchMatch, 0, min(limit, len(docs)))
	for _, doc := range docs {
		score := 0.0
		for _, term := range terms {
			tf := float64(doc.termFreq[term])
			if tf == 0 {
				continue
			}
			docFreq := float64(df[term])
			idf := math.Log(1.0 + (docCount-docFreq+0.5)/(docFreq+0.5))
			denom := tf + bm25K1*(1.0-bm25B+bm25B*float64(doc.length)/avgDL)
			score += idf * (tf * (bm25K1 + 1.0)) / denom
		}
		if score <= 0 {
			continue
		}
		matches = append(matches, SearchMatch{
			Target:  doc.target,
			Line:    doc.line,
			Score:   math.Round(score*1000) / 1000,
			Snippet: doc.snippet,
		})
	}

	slices.SortFunc(matches, func(a, b SearchMatch) int {
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Target, b.Target); c != 0 {
			return c
		}
		return cmp.Compare(a.Line, b.Line)
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches, nil
}

func splitMarkdownChunks(target, text string) []searchDoc {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var (
		docs       []searchDoc
		buf        []string
		chunkStart int
	)
	flush := func() {
		if len(buf) == 0 {
			return
		}
		joined := strings.TrimSpace(strings.Join(buf, "\n"))
		buf = buf[:0]
		if joined == "" {
			return
		}
		tf, length := countDocTerms(joined)
		if length == 0 {
			return
		}
		docs = append(docs, searchDoc{
			target:   target,
			line:     chunkStart,
			snippet:  trimSnippet(joined),
			termFreq: tf,
			length:   length,
		})
	}

	for idx, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			flush()
			continue
		}
		if strings.HasPrefix(trimmed, "#") && len(buf) > 0 {
			flush()
		}
		if len(buf) == 0 {
			chunkStart = idx + 1
		}
		buf = append(buf, rawLine)
		if len(buf) >= maxChunkLines {
			flush()
		}
	}
	flush()
	return docs
}

// tokenizeSearchKeywords 将检索输入切分为去重后的 ASCII 词项、多字 CJK bigram 与单字 CJK unigram。
func tokenizeSearchKeywords(text string) []string {
	raw := tokenizeText(text, false)
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, token := range raw {
		if _, dup := seen[token]; dup {
			continue
		}
		seen[token] = struct{}{}
		out = append(out, token)
	}
	return out
}

func countDocTerms(text string) (map[string]int, int) {
	tokens := tokenizeText(text, true)
	tf := make(map[string]int, len(tokens))
	for _, token := range tokens {
		tf[token]++
	}
	return tf, len(tokens)
}

// tokenizeText 统一处理中英文分词：
// 连续 ASCII 字母/数字/下划线合并为小写词；连续非 ASCII 字符输出相邻 bigram，
// 文档索引模式额外补充单字以精确匹配 1 字中文检索，检索模式仅在单字片段时输出单字。
func tokenizeText(text string, includeSingleCJK bool) []string {
	var (
		tokens   []string
		asciiBuf strings.Builder
		cjkRun   []rune
	)
	flushASCII := func() {
		if asciiBuf.Len() == 0 {
			return
		}
		tokens = append(tokens, asciiBuf.String())
		asciiBuf.Reset()
	}
	flushCJK := func() {
		if len(cjkRun) == 0 {
			return
		}
		if len(cjkRun) == 1 {
			tokens = append(tokens, string(cjkRun[0]))
		} else {
			for i := 0; i+1 < len(cjkRun); i++ {
				tokens = append(tokens, string(cjkRun[i:i+2]))
			}
			if includeSingleCJK {
				for _, r := range cjkRun {
					tokens = append(tokens, string(r))
				}
			}
		}
		cjkRun = cjkRun[:0]
	}

	for _, r := range text {
		switch {
		case r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'):
			flushCJK()
			asciiBuf.WriteRune(unicode.ToLower(r))
		case r >= utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			flushASCII()
			cjkRun = append(cjkRun, unicode.ToLower(r))
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return tokens
}

func trimSnippet(text string) string {
	if len(text) <= maxSnippetBytes {
		return text
	}
	cut := maxSnippetBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return strings.TrimSpace(text[:cut]) + "..."
}
