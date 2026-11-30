package domain

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func TestQueryTermsDropsStopWordsAndDuplicates(t *testing.T) {
	assert.Equal(t, []string{"neo4j", "backup", "schedule"}, QueryTerms("How is the Neo4j backup schedule? backup!"))
	assert.Equal(t, []string{}, QueryTerms("the a ?"))
	assert.Len(t, QueryTerms(strings.Repeat("word ", 3)+"alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigma"), MaxQueryTerms)
}

func TestRelevanceCountsTermsAndPhrase(t *testing.T) {
	terms := QueryTerms("deploy railway")
	assert.Equal(t, 0, Relevance("nothing here", "deploy railway", terms))
	assert.Equal(t, 1, Relevance("we deploy often", "deploy railway", terms))
	assert.Equal(t, 2, Relevance("Railway: deploy", "deploy railway", terms))
	assert.Equal(t, 4, Relevance("how to Deploy Railway services", "deploy railway", terms))
}

func TestRelevanceThresholdNeedsMostTerms(t *testing.T) {
	assert.Equal(t, []int{1, 1, 2, 2, 3, 4, 4, 11}, []int{RelevanceThreshold(0), RelevanceThreshold(1), RelevanceThreshold(2), RelevanceThreshold(3), RelevanceThreshold(4), RelevanceThreshold(5), RelevanceThreshold(6), RelevanceThreshold(MaxQueryTerms)})
	// A phrase match always passes, even for a query with no terms.
	assert.GreaterOrEqual(t, Relevance("see ?!", "?!", QueryTerms("?!")), RelevanceThreshold(0))
	terms := QueryTerms("shared finding")
	assert.Less(t, Relevance("Dependent finding cites first wording", "shared finding", terms), RelevanceThreshold(len(terms)))
}

func TestClaimExcerptPicksMatchingSection(t *testing.T) {
	text := "# Intro\n" + strings.Repeat("filler words here\n", 40) + "## Backups\nNeo4j backups run nightly.\n" + strings.Repeat("more text\n", 40) + "## Other\nunrelated\n"
	start, end := ClaimExcerpt(text, "neo4j backups", QueryTerms("neo4j backups"), 512)
	assert.True(t, strings.HasPrefix(text[start:end], "## Backups\n"))
	assert.Contains(t, text[start:end], "Neo4j backups run nightly.")
	assert.LessOrEqual(t, end-start, 512)

	// No match shows the start of the note; a short note is shown whole.
	start, end = ClaimExcerpt(text, "", nil, 512)
	assert.Equal(t, 0, start)
	assert.Equal(t, 512, end)
	start, end = ClaimExcerpt("short", "x", nil, 512)
	assert.Equal(t, [2]int{0, 5}, [2]int{start, end})
}

func TestClaimExcerptIgnoresHeadingsInCodeFences(t *testing.T) {
	text := "# Setup\n```sh\n# install\nmake\n```\n" + strings.Repeat("setup detail\n", 60) + "# Install\nthe real install section\n"
	start, end := ClaimExcerpt(text, "install section", QueryTerms("install section"), 300)
	assert.True(t, strings.HasPrefix(text[start:end], "# Install\n"))
}

func TestClaimExcerptStartsAtTheMatchInALongSection(t *testing.T) {
	text := "# Notes\n" + strings.Repeat("padding line\n", 200) + "the needle is here\n" + strings.Repeat("tail\n", 10)
	start, end := ClaimExcerpt(text, "needle", QueryTerms("needle"), 256)
	assert.Contains(t, text[start:end], "the needle is here")
	assert.LessOrEqual(t, end-start, 256)
}

func TestClaimExcerptKeepsWholeRunes(t *testing.T) {
	text := strings.Repeat("猫", 400)
	start, end := ClaimExcerpt(text, "", nil, 512)
	assert.True(t, utf8.ValidString(text[start:end]))
	assert.Equal(t, 510, end-start)
	assert.Equal(t, [2]int{3, 6}, func() [2]int { a, b := RuneSpan(text, 1, 7); return [2]int{a, b} }())
}

func TestClaimExcerptFindsNonASCIICaseMatch(t *testing.T) {
	text := "# Notes\n" + strings.Repeat("filler words here. ", 300) + "\nLa grande ÉCOLE de Paris.\n"
	start, end := ClaimExcerpt(text, "école", QueryTerms("école"), 600)
	assert.Contains(t, text[start:end], "ÉCOLE")
}

func TestClaimExcerptMatchesWhereRelevanceDoes(t *testing.T) {
	// strings.ToLower maps İ to i, but case-insensitive regexp folding does not.
	text := "# Notes\n" + strings.Repeat("filler words here. ", 300) + "\nTrip to İSTANBUL in May.\n"
	terms := QueryTerms("istanbul")
	assert.Positive(t, Relevance(text, "istanbul", terms))
	start, end := ClaimExcerpt(text, "istanbul", terms, 600)
	assert.Contains(t, text[start:end], "İSTANBUL")
}

func TestSectionsFollowCommonMarkFencesAndIndentedHeadings(t *testing.T) {
	text := "intro\n   ## Indented\nbody\n````\n```\n# not a heading\n```\n````\n# Real\nend\n    # indented code, not a heading\n"
	var starts []string
	for _, s := range sections(text) {
		starts = append(starts, strings.SplitN(text[s[0]:s[1]], "\n", 2)[0])
	}
	assert.Equal(t, []string{"intro", "   ## Indented", "# Real"}, starts)
}

func TestClaimExcerptPrefersBodyOverFrontMatter(t *testing.T) {
	front := "---\ntitle: Batting Cleanup\naliases:\n  - Toledo Cleanup\n---\n\n"
	body := "# Batting Cleanup\n\nA civic app for Toledo neighborhoods.\n" + strings.Repeat("More detail. ", 40) + "\n"
	text := front + body + "## Later\n\n" + strings.Repeat("Unrelated text. ", 40) + "\n"
	start, end := ClaimExcerpt(text, "Toledo", QueryTerms("Toledo"), 256)
	if start != len(front) || !strings.Contains(text[start:end], "Toledo neighborhoods") {
		t.Fatalf("excerpt %d-%d = %q, want the body section", start, end, text[start:end])
	}
}

func TestClaimExcerptShowsFrontMatterWhenOnlyItMatches(t *testing.T) {
	front := "---\ntitle: Batting Cleanup\naliases:\n  - Toledo Cleanup\n---\n"
	text := front + "# Batting Cleanup\n\n" + strings.Repeat("A civic app. ", 60) + "\n"
	start, end := ClaimExcerpt(text, "Toledo", QueryTerms("Toledo"), 256)
	if start != 0 || end != len(front) {
		t.Fatalf("excerpt %d-%d = %q, want the front matter", start, end, text[start:end])
	}
}

func TestFrontMatterEnd(t *testing.T) {
	for _, c := range []struct {
		text string
		want int
	}{
		{"---\na: 1\n---\nbody", 13},
		{"---\r\na: 1\r\n...\r\nbody", 16},
		{"---\na: 1\nno close", 0},
		{"# Title\n---\n", 0},
		{"", 0},
	} {
		if got := frontMatterEnd(c.text); got != c.want {
			t.Errorf("frontMatterEnd(%q) = %d, want %d", c.text, got, c.want)
		}
	}
}
