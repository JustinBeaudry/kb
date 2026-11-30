package domain

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxClaimTextBytes bounds one claim's text. A note is stored whole; retrieval
// returns the relevant section of a long note and pages through the rest when
// the note itself is asked for, so no single note fills an answer.
const MaxClaimTextBytes = 1 << 20

// MaxQueryTerms bounds how many distinct words of a query rank results.
const MaxQueryTerms = 16

// MinExcerptBytes is the smallest excerpt retrieval shrinks a claim to before
// it gives up on fitting the claim into a budget.
const MinExcerptBytes = 256

// ExcerptBytes is the most of one claim's text a search result shows at once.
// A quarter of the budget leaves room for several notes in one answer.
func ExcerptBytes(budget int) int {
	return min(max(budget/4, 512), 4096)
}

var stopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true, "be": true, "but": true, "by": true,
	"do": true, "does": true, "for": true, "from": true, "how": true, "i": true, "if": true, "in": true, "is": true,
	"it": true, "its": true, "me": true, "my": true, "of": true, "on": true, "or": true, "our": true, "so": true,
	"that": true, "the": true, "their": true, "then": true, "there": true, "these": true, "this": true, "to": true,
	"was": true, "we": true, "were": true, "what": true, "when": true, "where": true, "which": true, "who": true,
	"why": true, "will": true, "with": true, "you": true, "your": true,
}

// QueryTerms splits a free-text query into its distinct lowercase words,
// without common stop words, in first-seen order. Graph search and the
// service's ranking use the same terms.
func QueryTerms(query string) []string {
	words := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '-'
	})
	seen := map[string]bool{}
	terms := []string{}
	for _, w := range words {
		w = strings.Trim(w, "-_")
		if utf8.RuneCountInString(w) < 2 || stopWords[w] || seen[w] {
			continue
		}
		seen[w] = true
		terms = append(terms, w)
		if len(terms) == MaxQueryTerms {
			break
		}
	}
	return terms
}

// Relevance scores text against a query: one point per distinct term present,
// plus one point per term again when the whole query appears as a phrase. It
// matches the graph search's ordering exactly.
func Relevance(text, query string, terms []string) int {
	lower := strings.ToLower(text)
	score := 0
	for _, t := range terms {
		if strings.Contains(lower, t) {
			score++
		}
	}
	if q := strings.ToLower(query); q != "" && strings.Contains(lower, q) {
		score += max(len(terms), 1)
	}
	return score
}

// RelevanceThreshold is the least Relevance score a claim needs to match a
// query of n terms: every term of a short query and most terms of a longer
// one. The whole query as a phrase always matches.
func RelevanceThreshold(n int) int {
	return max(n-n/3, 1)
}

// ClaimExcerpt picks the byte span of text a search result shows: the markdown
// heading section that best matches the query (the first on a tie), cut to at
// most limit bytes on whole UTF-8 runes. A section longer than limit starts
// at the line of its first match when the match would otherwise be cut off.
func ClaimExcerpt(text, query string, terms []string, limit int) (int, int) {
	if len(text) <= limit {
		return 0, len(text)
	}
	bestStart, bestEnd, bestScore := 0, len(text), -1
	for _, s := range sections(text) {
		if score := Relevance(text[s[0]:s[1]], query, terms); score > bestScore {
			bestStart, bestEnd, bestScore = s[0], s[1], score
		}
	}
	start := bestStart
	if bestEnd-bestStart > limit {
		if at := firstMatch(text[bestStart:bestEnd], query, terms); at >= 0 && at+64 > limit {
			line := strings.LastIndexByte(text[bestStart:bestStart+at], '\n') + 1
			start = bestStart + max(line, at-limit/4)
		}
	}
	end := min(bestEnd, start+limit)
	return RuneSpan(text, start, end)
}

// sections splits markdown text at ATX headings ("# Title" through "######").
// Text before the first heading is its own section.
func sections(text string) [][2]int {
	var out [][2]int
	start, inFence := 0, false
	for at := 0; at < len(text); {
		next := strings.IndexByte(text[at:], '\n')
		lineEnd := len(text)
		if next >= 0 {
			lineEnd = at + next + 1
		}
		line := strings.TrimRight(text[at:lineEnd], "\r\n")
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inFence = !inFence
		} else if !inFence && isHeading(line) && at > start {
			out = append(out, [2]int{start, at})
			start = at
		}
		at = lineEnd
	}
	return append(out, [2]int{start, len(text)})
}

func isHeading(line string) bool {
	n := 0
	for n < len(line) && n < 7 && line[n] == '#' {
		n++
	}
	return n >= 1 && n <= 6 && (n == len(line) || line[n] == ' ' || line[n] == '\t')
}

// firstMatch is the byte offset of the earliest term or phrase in s, or -1.
// Offsets come from an ASCII-only lowercase copy so they stay valid in s.
func firstMatch(s, query string, terms []string) int {
	lower := []byte(s)
	for i, b := range lower {
		if 'A' <= b && b <= 'Z' {
			lower[i] = b + 'a' - 'A'
		}
	}
	at := -1
	for _, t := range append([]string{strings.ToLower(query)}, terms...) {
		if t == "" {
			continue
		}
		if i := strings.Index(string(lower), t); i >= 0 && (at < 0 || i < at) {
			at = i
		}
	}
	return at
}

// RuneSpan narrows [start,end) of text to whole UTF-8 runes: a start inside a
// rune moves forward and an end inside a rune moves back.
func RuneSpan(text string, start, end int) (int, int) {
	start, end = max(start, 0), min(end, len(text))
	for start < end && !utf8.RuneStart(text[start]) {
		start++
	}
	for end > start && end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	return start, end
}
