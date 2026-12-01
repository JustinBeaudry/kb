package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const fixturePolicy = `{"ProjectID":"sample","ExpectedRevision":"","Policy":{"Revision":"initial"}}`
const fixturePolicyResult = `{"Revision":"initial","RawHistoryRetention":7776000000000000,"InactiveTaskRetention":2592000000000000,"BackupRetention":2592000000000000}`
const fixtureOwnerKey = "79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798"

func testConfig(t *testing.T) config {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.Chmod(root, 0700))
	return config{
		installationID: "installation", hostInstallationID: "installation",
		ownerID: "owner", ownerKey: fixtureOwnerKey, project: "sample",
		journalNamespace: "test",
		policy:           []byte(fixturePolicy), root: root, credentialPath: filepath.Join(root, "credential"),
	}
}

type fakeHost struct {
	mutations         []string
	journal           bool
	policy            bool
	setupError        error
	journalErr        error
	policyErr         error
	journalNotWritten bool
	ownerID           string
	ownerKey          string
	notReady          bool
}

func (h *fakeHost) run(_ context.Context, op string, args []string, _ []byte, credential *os.File) (string, string, error) {
	switch op {
	case "status":
		if h.notReady {
			return "", "", errors.New("not ready")
		}
		return `{"Version":1,"Code":"ok","Status":{"HostReady":true,"Maintenance":{"phase":"bootstrap","active":0,"unknown":0}}}`, "", nil
	case "owner-status":
		out, err := json.Marshal(struct{ ID, PublicKey string }{h.ownerID, h.ownerKey})
		return string(out), "", err
	case "setup":
		h.mutations = append(h.mutations, op)
		h.ownerID, h.ownerKey = args[1], args[3]
		if h.setupError != nil {
			return "", "", h.setupError
		}
		_, err := credential.WriteString(strings.Repeat("b", 64) + "\n")
		return "", "", err
	case "journal-init":
		h.mutations = append(h.mutations, op)
		h.journal = !h.journalNotWritten
		return "", "", h.journalErr
	case "journal-check":
		if !h.journal {
			return "", "journal-check: journal_missing\n", errors.New("journal missing")
		}
		return `{"Namespace":"test","Sequence":0,"Digest":"head"}`, "", nil
	case "policy":
		if !h.policy {
			return "", "policy: policy_missing\n", errors.New("policy missing")
		}
		return fixturePolicyResult, "", nil
	case "policy-update":
		h.mutations = append(h.mutations, op)
		if h.policyErr != nil {
			return "", "", h.policyErr
		}
		h.policy = true
		return fixturePolicyResult, "", nil
	default:
		return "", "", errors.New("unexpected operation")
	}
}

func TestBootstrapDoesNotStageSetupBeforeHostReadiness(t *testing.T) {
	cfg := testConfig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	t.Cleanup(cancel)
	host := &fakeHost{notReady: true}
	require.ErrorContains(t, bootstrap(ctx, cfg, host.run), "graph host")
	require.NoFileExists(t, filepath.Join(cfg.root, "state.json"))
	require.NoFileExists(t, cfg.credentialPath)
	host.notReady = false
	require.NoError(t, bootstrap(t.Context(), cfg, host.run))
}

func TestBootstrapRerunRefusesAnUnexpectedPersistedOwner(t *testing.T) {
	cfg := testConfig(t)
	host := &fakeHost{}
	require.NoError(t, bootstrap(t.Context(), cfg, host.run))
	host.ownerKey = strings.Repeat("c", 64)
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "owner")
	require.Equal(t, []string{"setup", "journal-init", "policy-update"}, host.mutations)
}

func TestBootstrapRefusesReusedJournalBeforeInitialization(t *testing.T) {
	cfg := testConfig(t)
	host := &fakeHost{journal: true}
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "already exists")
	require.Equal(t, []string{"setup"}, host.mutations)
}

func TestBootstrapResumesOnlyReadBackAbsentMutations(t *testing.T) {
	cfg := testConfig(t)
	host := &fakeHost{journalErr: errors.New("lost result"), journalNotWritten: true}
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "journal")
	host.journalErr, host.journalNotWritten = nil, false
	host.policyErr = errors.New("lost result")
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "policy")
	host.policyErr = nil
	require.NoError(t, bootstrap(t.Context(), cfg, host.run))
	require.Equal(t, []string{"setup", "journal-init", "journal-init", "policy-update", "policy-update"}, host.mutations)
}

func TestBootstrapRejectsInvalidPolicyBeforeMutations(t *testing.T) {
	cfg := testConfig(t)
	cfg.policy = []byte(`{"ProjectID":"sample","Policy":{"Revision":"initial","SpoolLimitBytes":-1}}`)
	host := &fakeHost{}
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "policy")
	require.Empty(t, host.mutations)
}

func TestBootstrapRejectsInvalidOwnerPointBeforeMutations(t *testing.T) {
	cfg := testConfig(t)
	cfg.ownerKey = strings.Repeat("f", 64)
	host := &fakeHost{}
	require.ErrorContains(t, bootstrap(t.Context(), cfg, host.run), "owner public key")
	require.Empty(t, host.mutations)
	require.NoFileExists(t, filepath.Join(cfg.root, "state.json"))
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
