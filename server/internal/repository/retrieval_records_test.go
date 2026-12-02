package repository

import (
	"testing"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestEmptyRetrievalRecordsDoNotAccessGraph(t *testing.T) {
	repo := NewRetrievalRepository(nil)
	// No transaction or driver is available. Only a nonempty lookup needs either.
	empty, err := repo.records(t.Context(), nil, nil)
	require.NoError(t, err)
	require.Empty(t, empty)
	_, err = repo.records(t.Context(), nil, []string{"a-revision"})
	require.ErrorIs(t, err, domain.ErrInvalidInput)
}
