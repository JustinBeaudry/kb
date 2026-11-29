package main

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/JustinBeaudry/kb/server/internal/domain"
)

func TestFailureLineNamesTheRuntimeUserWhenRunAsAnotherUser(t *testing.T) {
	line := failureLine(wrongUserError{uid: 7474, gid: 7474})
	require.Equal(t, "supervisor_wrong_user: run as the graph runtime user: setpriv --reuid=7474 --regid=7474 --clear-groups kb-supervisor COMMAND\n", line)
	require.True(t, errors.Is(wrongUserError{uid: 1, gid: 1}, domain.ErrForbidden))
}

func TestFailureLineKeepsTheGenericLineForOtherFailures(t *testing.T) {
	require.Equal(t, "supervisor_unavailable: inspect protected status and docs/runbooks/recovery.md\n", failureLine(domain.ErrUnavailable))
	require.Equal(t, "supervisor_unavailable: inspect protected status and docs/runbooks/recovery.md\n", failureLine(domain.ErrForbidden))
}
