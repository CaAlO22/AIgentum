// rag.go：持久记忆的 RAG 检索实现（纯标准库，零外部依赖）。
//
// 检索管道：分词 -> TF-IDF 加权 -> 余弦相似度 -> Top-N。
// 分词策略兼顾中英文：
//   - ASCII 连续字母/数字串作为一个词元（小写化）；
//   - CJK 字符采用字符 bigram（单字孤立时退化为 unigram），
//     这是无词典场景下中文子串匹配的常规做法。
package mem

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// minScore 相似度阈值：低于该分数的结果视为无关，不注入提示词。
const minScore = 0.12

// minQueryTokens 查询至少需要的词元数（过短的查询跳过检索，避免噪音）。
const minQueryTokens = 2

// tokenize 分词并统计词频。
func tokenize(s string) map[string]int {
	tf := map[string]int{}
	var word []rune
	var cjk []rune

	flushWord := func() {
		if len(word) > 0 {
			tf[strings.ToLower(string(word))]++
			word = word[:0]
		}
	}
	flushCJK := func() {
		if len(cjk) == 0 {
			return
		}
		if len(cjk) == 1 {
			tf[string(cjk)]++
		}
		for i := 0; i+1 < len(cjk); i++ {
			tf[string(cjk[i:i+2])]++
		}
		cjk = cjk[:0]
	}

	for _, r := range s {
		switch {
		case unicode.Is(unicode.Latin, r) || unicode.IsDigit(r) || r == '_' || r == '-':
			// 拉丁字母/数字（含扩展）积累为词
			word = append(word, r)
		case isCJK(r):
			flushWord()
			cjk = append(cjk, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return tf
}

// isCJK 判断是否中日韩统一表意文字（含扩展A）。
func isCJK(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF)
}

// docVector 一条记忆的 TF-IDF 向量。
type docVector struct {
	vec  map[string]float64
	norm float64 // 向量 L2 范数
}

// ragIndex 记忆检索索引：docs 与 entries 顺序对齐。
type ragIndex struct {
	entries []Entry
	docs    []docVector
}

// buildIndex 构建检索索引：计算各文档的 IDF 加权向量与范数。
func buildIndex(entries []Entry) *ragIndex {
	n := float64(len(entries))
	// 文档频率
	df := map[string]int{}
	tfs := make([]map[string]int, len(entries))
	for i, e := range entries {
		tfs[i] = tokenize(e.Content)
		for t := range tfs[i] {
			df[t]++
		}
	}
	// idf(t) = ln((N+1)/(df+1)) + 1（平滑，避免零值与负值）
	idf := func(t string) float64 {
		d := float64(df[t])
		return math.Log((n+1)/(d+1)) + 1
	}

	ix := &ragIndex{entries: entries, docs: make([]docVector, len(entries))}
	for i := range entries {
		vec := map[string]float64{}
		var norm float64
		total := 0
		for _, c := range tfs[i] {
			total += c
		}
		for t, c := range tfs[i] {
			w := (float64(c) / float64(total)) * idf(t)
			vec[t] = w
			norm += w * w
		}
		norm = math.Sqrt(norm)
		ix.docs[i] = docVector{vec: vec, norm: norm}
	}
	return ix
}

// 自适应选取（SearchAdaptive）参数：
// 基础选取 3 条；排位第 4、5 的结果若相似度不低于第 3 条的 90% 则一并选入。
const (
	adaptiveBase     = 3
	adaptiveMax      = 5
	adaptiveMinRatio = 0.9
)

// scored 一条通过阈值的结果及其相似度得分。
type scored struct {
	idx   int
	score float64
}

// searchScored 返回所有通过阈值的结果（按分数降序），供两种选取策略复用。
func (ix *ragIndex) searchScored(query string) []scored {
	qtf := tokenize(query)
	if len(qtf) < minQueryTokens {
		return nil
	}
	// 查询向量按同一 IDF 体系加权；未出现在文档集中的词元按 df=1 处理
	// （少见词权重更高，保证专有名词查询的区分度）。
	total := 0
	for _, c := range qtf {
		total += c
	}
	qvec := map[string]float64{}
	var qnorm float64
	for t, c := range qtf {
		w := (float64(c) / float64(total)) * (math.Log(float64(len(ix.docs)+1)/2) + 1)
		qvec[t] = w
		qnorm += w * w
	}
	qnorm = math.Sqrt(qnorm)
	if qnorm == 0 {
		return nil
	}

	var hits []scored
	for i, d := range ix.docs {
		if d.norm == 0 {
			continue
		}
		var dot float64
		for t, qw := range qvec {
			if dw, ok := d.vec[t]; ok {
				dot += qw * dw
			}
		}
		if score := dot / (qnorm * d.norm); score >= minScore {
			hits = append(hits, scored{idx: i, score: score})
		}
	}
	if len(hits) == 0 {
		return nil
	}
	sort.SliceStable(hits, func(a, b int) bool { return hits[a].score > hits[b].score })
	return hits
}

// search 检索与 query 最相关的 n 条记忆（低于阈值的结果被过滤，按分数降序）。
func (ix *ragIndex) search(query string, n int) []Entry {
	hits := ix.searchScored(query)
	if len(hits) > n {
		hits = hits[:n]
	}
	if len(hits) == 0 {
		return nil
	}
	out := make([]Entry, len(hits))
	for i, h := range hits {
		out[i] = ix.entries[h.idx]
	}
	return out
}

// searchAdaptive 自适应选取（引擎每轮注入用）：基础取前 3 条；
// 排位第 4、5 的结果若相似度不低于第 3 条的 90% 则一并选入，最多 5 条。
// 通过阈值的结果不足 3 条时有多少取多少（不硬凑无关条目）。
func (ix *ragIndex) searchAdaptive(query string) []Entry {
	hits := ix.searchScored(query)
	if len(hits) == 0 {
		return nil
	}
	n := adaptiveBase
	if n > len(hits) {
		n = len(hits)
	}
	if n == adaptiveBase && len(hits) > adaptiveBase {
		// 第 4、5 条与第 3 条相似度差距在 10% 以内时扩展选取。
		boundary := hits[adaptiveBase-1].score
		for i := adaptiveBase; i < len(hits) && i < adaptiveMax; i++ {
			if hits[i].score < boundary*adaptiveMinRatio {
				break
			}
			n = i + 1
		}
	}
	out := make([]Entry, n)
	for i := 0; i < n; i++ {
		out[i] = ix.entries[hits[i].idx]
	}
	return out
}
