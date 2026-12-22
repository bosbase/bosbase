package apis

import (
	"fmt"
	"strings"
	"unicode"

	"dbx"
)

// Keyword matching of the memories and conversations, used when there is no embedding
// (and as the keyword leg of the hybrid search). Queries are usually whole sentences, so
// a text matches when it contains any of the meaningful words of the query; the texts
// containing more of them rank higher. Chinese, Japanese and Korean have no spaces
// between words, therefore their runs are matched by character bigrams.

const mcpMaxKeywordTerms = 24

var mcpStopWords = mcpWordSet("a about all am an and any are as at be been but by can could did do does for from had has have " +
	"he her him his how i if in into is it its like me my no not of on or our she should so some than that the their them then " +
	"there these they this to up us user was we were what when where which who why will with would you your")

// mcpCJKStopWords split the CJK runs, longer entries first.
var mcpCJKStopWords = []string{
	"用户", "什么", "怎么", "怎样", "哪些", "哪个", "哪里", "可以", "是否", "一个", "一下", "我们", "你们", "他们",
	"的", "了", "吗", "呢", "吧", "啊", "么", "我", "你", "他", "她", "它",
}

func mcpWordSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(s) {
		set[w] = true
	}
	return set
}

// mcpKeywordTerm is a part of a query searched on its own.
type mcpKeywordTerm struct {
	text string
	cjk  bool
	// loose terms match when both characters of a two character word appear
	// anywhere (eg. a verb and its object separated by a measure word)
	loose bool
}

func mcpIsCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// mcpKeywordTerms splits a query into the terms to search for.
func mcpKeywordTerms(query string) []mcpKeywordTerm {
	terms := []mcpKeywordTerm{}
	seen := map[mcpKeywordTerm]bool{}
	add := func(t mcpKeywordTerm) {
		if !seen[t] && len(terms) < mcpMaxKeywordTerms {
			seen[t] = true
			terms = append(terms, t)
		}
	}

	var run []rune
	runCJK := false
	flush := func() {
		if len(run) == 0 {
			return
		}
		text := string(run)
		run = run[:0]
		if !runCJK {
			if len([]rune(text)) > 1 && !mcpStopWords[text] {
				add(mcpKeywordTerm{text: text})
			}
			return
		}
		for _, stop := range mcpCJKStopWords {
			text = strings.ReplaceAll(text, stop, " ")
		}
		for _, segment := range strings.Fields(text) {
			chars := []rune(segment)
			for i := 0; i+1 < len(chars); i++ {
				add(mcpKeywordTerm{text: string(chars[i : i+2]), cjk: true})
			}
			if len(chars) == 2 {
				add(mcpKeywordTerm{text: segment, cjk: true, loose: true})
			}
		}
	}

	for _, r := range strings.ToLower(query) {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) {
			flush()
			continue
		}
		if cjk := mcpIsCJK(r); cjk != runCJK {
			flush()
			runCJK = cjk
		}
		run = append(run, r)
	}
	flush()

	return terms
}

// mcpKeywordMatch returns the SQL condition and score expression of a keyword search of
// query in the text expression, adding the needed params.
func mcpKeywordMatch(text, query string, params dbx.Params) (string, string) {
	params["q"] = query
	params["like"] = "%" + escapeLike(query) + "%"

	fts := "to_tsvector('simple', " + text + ") @@ plainto_tsquery('simple', {:q})"
	phrase := "(" + text + ") ILIKE {:like}"
	conds := []string{fts, phrase}

	hits := []string{}
	words := 0
	for i, t := range mcpKeywordTerms(query) {
		key := fmt.Sprintf("kw%d", i)
		var cond string
		weight := "1.0"
		switch {
		case t.loose:
			chars := []rune(t.text)
			params[key+"a"] = "%" + string(chars[0]) + "%"
			params[key+"b"] = "%" + string(chars[1]) + "%"
			cond = fmt.Sprintf("((%s) ILIKE {:%sa} AND (%s) ILIKE {:%sb})", text, key, text, key)
			weight = "0.5"
		case t.cjk:
			params[key] = "%" + t.text + "%"
			cond = fmt.Sprintf("(%s) ILIKE {:%s}", text, key)
			words++
		default:
			// a prefix of a word, so that "car" matches "cars" but not "scar"
			// (the terms contain only letters and digits)
			params[key] = `\m` + t.text
			cond = fmt.Sprintf("(%s) ~* {:%s}", text, key)
			words++
		}
		conds = append(conds, cond)
		hits = append(hits, "(CASE WHEN "+cond+" THEN "+weight+" ELSE 0 END)")
	}

	score := "ts_rank(to_tsvector('simple', " + text + "), plainto_tsquery('simple', {:q}))" +
		" + (CASE WHEN " + fts + " THEN 0.5 ELSE 0 END)" +
		" + (CASE WHEN " + phrase + " THEN 0.3 ELSE 0 END)"
	if len(hits) > 0 {
		score += fmt.Sprintf(" + 0.5 * (%s) / %d", strings.Join(hits, " + "), max(words, 1))
	}

	return "(" + strings.Join(conds, " OR ") + ")", score
}
