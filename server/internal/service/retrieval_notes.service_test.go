package service

import (
	"strings"
	"testing"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// longNote is a whole note of several markdown sections, much larger than
// any retrieval budget.
func longNote() string {
	var b strings.Builder
	b.WriteString("# Mangaverse\n")
	for i := range 3000 {
		b.WriteString("Chapter notes line, padding to make the note large. ")
		if i%100 == 0 {
			b.WriteString("\n")
		}
	}
	b.WriteString("\n## Release schedule\nVolume nine ships in March, translated by the night shift.\n")
	b.WriteString(strings.Repeat("Trailing notes.\n", 500))
	return b.String()
}

func TestSearchShowsTheMatchingSectionOfALongNote(t *testing.T) {
	s, f, p, r := retrievalSetup(t)
	note := longNote()
	f.claims = []domain.ClaimRevision{{ClaimID: "manga", Revision: "manga-r1", Text: note, Scope: domain.Scope{ProjectID: "demo"}, Status: domain.ClaimVerified}}
	f.eligible["manga-r1"] = true
	r.Query = "volume nine release"
	out, err := s.Retrieve(t.Context(), p, r)
	require.NoError(t, err)
	require.Len(t, out.Chunks, 1)
	c := out.Chunks[0]
	assert.Contains(t, c.Warnings, "claim_excerpt")
	require.NotNil(t, c.Passage)
	assert.True(t, strings.HasPrefix(c.Text, "## Release schedule\n"))
	assert.Contains(t, c.Text, "Volume nine ships in March")
	assert.Equal(t, note[c.Passage.StartByte:c.Passage.EndByte], c.Text)
	assert.Equal(t, int64(len(note)), c.Passage.SourceBytes)
	assert.LessOrEqual(t, len(c.Text), domain.ExcerptBytes(r.BudgetBytes))
	assert.LessOrEqual(t, wireLen(t, out), r.BudgetBytes)
}

func TestOneAnswerHoldsPartsOfSeveralLongNotes(t *testing.T) {
	s, f, p, r := retrievalSetup(t)
	r.Mode = domain.RetrievalEvidence
	r.BudgetBytes = domain.EvidenceBudget
	for _, id := range []string{"a", "b", "c"} {
		f.claims = append(f.claims, domain.ClaimRevision{ClaimID: id, Revision: id, Text: longNote(), Scope: domain.Scope{ProjectID: "demo"}, Status: domain.ClaimVerified})
		f.eligible[id] = true
	}
	r.Query = "release schedule"
	out, err := s.Retrieve(t.Context(), p, r)
	require.NoError(t, err)
	assert.Len(t, out.Chunks, 3, "no single note fills the answer")
	assert.LessOrEqual(t, wireLen(t, out), r.BudgetBytes)
}

func TestSearchByIDPagesThroughTheWholeNote(t *testing.T) {
	s, f, p, r := retrievalSetup(t)
	note := longNote() + "猫の終わり"
	f.claims = []domain.ClaimRevision{{ClaimID: "manga", Revision: "manga-r1", Text: note, Scope: domain.Scope{ProjectID: "demo"}, Status: domain.ClaimVerified}}
	f.eligible["manga-r1"] = true
	r.Query = "manga"
	var read strings.Builder
	for pages := 0; ; pages++ {
		require.Less(t, pages, 200)
		out, err := s.Retrieve(t.Context(), p, r)
		require.NoError(t, err)
		require.Len(t, out.Chunks, 1)
		c := out.Chunks[0]
		require.NotNil(t, c.Passage)
		assert.Equal(t, int64(read.Len()), c.Passage.StartByte, "pages are contiguous")
		assert.Equal(t, note[c.Passage.StartByte:c.Passage.EndByte], c.Text)
		assert.LessOrEqual(t, wireLen(t, out), r.BudgetBytes)
		read.WriteString(c.Text)
		if out.Continuation == "" {
			break
		}
		r.Continuation = out.Continuation
	}
	assert.Equal(t, note, read.String())
}

func TestSearchRanksNotesMatchingMoreOfTheQueryFirst(t *testing.T) {
	s, f, p, r := retrievalSetup(t)
	f.claims = []domain.ClaimRevision{
		{ClaimID: "a", Revision: "a", Text: "Railway is our host.", Scope: domain.Scope{ProjectID: "demo"}, Status: domain.ClaimVerified},
		{ClaimID: "b", Revision: "b", Text: "Deploy the api to Railway from main.", Scope: domain.Scope{ProjectID: "demo"}, Status: domain.ClaimVerified},
		{ClaimID: "c", Revision: "c", Text: "Unrelated.", Scope: domain.Scope{ProjectID: "demo"}, Status: domain.ClaimVerified},
	}
	for _, c := range f.claims {
		f.eligible[c.Revision] = true
	}
	r.Query = "how do we deploy to railway"
	out, err := s.Retrieve(t.Context(), p, r)
	require.NoError(t, err)
	require.Len(t, out.Chunks, 3)
	assert.Equal(t, []string{"b", "a", "c"}, []string{out.Chunks[0].RecordID, out.Chunks[1].RecordID, out.Chunks[2].RecordID})
}
