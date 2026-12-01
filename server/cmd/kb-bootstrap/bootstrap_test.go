package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const fixturePolicy = `{"ProjectID":"sample","ExpectedRevision":"","Policy":{"Revision":"initial"}}`
const fixturePolicyResult = `{"Revision":"initial","RawHistoryRetention":7776000000000000,"InactiveTaskRetention":2592000000000000,"BackupRetention":2592000000000000}`

func testConfig(t *testing.T) config {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.Chmod(root, 0700))
	return config{
		installationID: "installation", hostInstallationID: "installation",
		ownerID: "owner", ownerKey: strings.Repeat("a", 64), project: "sample",
		policy: []byte(fixturePolicy), root: root, credentialPath: filepath.Join(root, "credential"),
	}
}

type fakeHost struct {
	mutations  []string
	journal    bool
	policy     bool
	setupError error
	journalErr error
}

func (h *fakeHost) run(_ context.Context, op string, _ []string, _ []byte, credential *os.File) (string, string, error) {
	switch op {
	case "status":
		return `{"Version":1,"Code":"ok","Status":{"HostReady":true,"Maintenance":{"phase":"bootstrap","active":0,"unknown":0}}}`, "", nil
	case "setup":
		h.mutations = append(h.mutations, op)
		if h.setupError != nil {
			return "", "", h.setupError
		}
		_, err := credential.WriteString(strings.Repeat("b", 64) + "\n")
		return "", "", err
	case "journal-init":
		h.mutations = append(h.mutations, op)
		h.journal = true
		return "", "", h.journalErr
	case "journal-check":
		if !h.journal {
			return "", "", errors.New("journal missing")
		}
		return `{"Namespace":"test","Sequence":0,"Digest":"head"}`, "", nil
	case "policy":
		if !h.policy {
			return "{}", "", nil
		}
		return fixturePolicyResult, "", nil
	case "policy-update":
		h.mutations = append(h.mutations, op)
		h.policy = true
		return fixturePolicyResult, "", nil
	default:
		return "", "", errors.New("unexpected operation")
	}
}

func TestBootstrapRerunDoesNotRepeatMutations(t *testing.T) {
	cfg := testConfig(t)
	host := &fakeHost{}
	require.NoError(t, bootstrap(t.Context(), cfg, host.run))
	require.NoError(t, bootstrap(t.Context(), cfg, host.run))
	require.Equal(t, []string{"setup", "journal-init", "policy-update"}, host.mutations)
	credential, err := os.ReadFile(cfg.credentialPath)
	require.NoError(t, err)
	require.Equal(t, strings.Repeat("b", 64)+"\n", string(credential))
}

func TestBootstrapStopsOnUnknownSetupWithoutCredential(t *testing.T) {
	cfg := testConfig(t)
	host := &fakeHost{setupError: errors.New("connection lost")}
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "setup")
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "setup")
	require.Equal(t, []string{"setup"}, host.mutations)
}

func TestBootstrapReconcilesJournalAfterLostAcknowledgement(t *testing.T) {
	cfg := testConfig(t)
	host := &fakeHost{journalErr: errors.New("connection lost")}
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "journal")
	require.NoError(t, bootstrap(t.Context(), cfg, host.run))
	require.Equal(t, []string{"setup", "journal-init", "policy-update"}, host.mutations)
}

func TestBootstrapRefusesDifferentHostBeforeMutation(t *testing.T) {
	cfg := testConfig(t)
	cfg.hostInstallationID = "wrong-host"
	host := &fakeHost{}
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "installation")
	require.Empty(t, host.mutations)
}

func TestBootstrapRefusesChangedInputs(t *testing.T) {
	cfg := testConfig(t)
	host := &fakeHost{}
	require.NoError(t, bootstrap(t.Context(), cfg, host.run))
	cfg.ownerID = "different-owner"
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "input")
	require.Equal(t, []string{"setup", "journal-init", "policy-update"}, host.mutations)
}
