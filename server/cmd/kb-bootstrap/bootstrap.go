package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/gateway"
	"github.com/JustinBeaudry/kb/server/internal/service"
	"golang.org/x/sys/unix"
)

type config struct {
	installationID, hostInstallationID, ownerID, ownerKey, project string
	root, credentialPath, journalNamespace                         string
	policy                                                         []byte
}

type hostCommand func(context.Context, string, []string, []byte, *os.File) (stdout, stderr string, err error)

type checkpoint struct {
	Fingerprint string
	Phase       string
}

type policyInput struct {
	ProjectID        string
	ExpectedRevision string
	Policy           domain.Policy
}

var hexCredential = regexp.MustCompile(`^[0-9a-f]{64}\n$`)

func bootstrap(ctx context.Context, cfg config, run hostCommand) error {
	if cfg.installationID != cfg.hostInstallationID || domain.ValidateIDs(cfg.installationID, cfg.ownerID, cfg.project, cfg.journalNamespace) != nil {
		return errors.New("installation identity or identifiers do not match the graph host")
	}
	ownerKey, err := (gateway.NostrIdentity{}).NormalizePublicKey(cfg.ownerKey)
	if err != nil {
		return errors.New("invalid owner public key")
	}
	cfg.ownerKey = ownerKey
	if cfg.credentialPath != filepath.Join(cfg.root, "credential") {
		return errors.New("invalid bootstrap credential path")
	}
	input, err := readPolicy(cfg.policy, cfg.project)
	if err != nil {
		return err
	}
	if err := os.Mkdir(cfg.root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return errors.New("cannot create protected bootstrap directory")
	}
	info, err := os.Lstat(cfg.root)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("bootstrap directory must be private")
	}
	lock, err := os.OpenFile(filepath.Join(cfg.root, "lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return errors.New("cannot open bootstrap lock")
	}
	defer func() { _ = lock.Close() }()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("bootstrap is already running on this host")
	}

	identity, _ := json.Marshal([]string{cfg.installationID, cfg.ownerID, strings.ToLower(cfg.ownerKey), cfg.project, cfg.journalNamespace, string(cfg.policy)})
	fingerprint := sha256.Sum256(identity)
	receipt := checkpoint{Fingerprint: hex.EncodeToString(fingerprint[:]), Phase: "new"}
	statePath := filepath.Join(cfg.root, "state.json")
	stored, err := os.ReadFile(statePath)
	if err == nil {
		if json.Unmarshal(stored, &receipt) != nil || receipt.Fingerprint != hex.EncodeToString(fingerprint[:]) {
			return errors.New("bootstrap input changed or checkpoint is invalid")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot read bootstrap checkpoint")
	}
	advance := func(phase string) error {
		receipt.Phase = phase
		return saveCheckpoint(cfg.root, statePath, receipt)
	}

	for {
		owner, err := inspectOwner(ctx, run)
		if err != nil {
			return err
		}
		if receipt.Phase != "new" && receipt.Phase != "setup-pending" && !matchesOwner(owner, cfg) {
			return errors.New("persisted owner differs from the configured bootstrap owner")
		}
		switch receipt.Phase {
		case "new":
			if owner.ID != "" || owner.PublicKey != "" {
				return errors.New("cannot bootstrap an existing graph owner")
			}
			args := []string{"--owner-id", cfg.ownerID, "--owner-public-key", cfg.ownerKey, "--project", cfg.project, "--credential-fd", "3"}
			if err := runMutation(ctx, run, "setup", args, nil, cfg.credentialPath, "new", "setup-pending", advance); err != nil {
				return err
			}
		case "setup-pending":
			if owner.ID == "" && owner.PublicKey == "" {
				if err := clearEmptyCredential(cfg.credentialPath); err != nil {
					return err
				}
				if err := advance("new"); err != nil {
					return err
				}
				continue
			}
			if !matchesOwner(owner, cfg) || !credentialPresent(cfg.credentialPath) {
				return errors.New("setup outcome unknown; inspect the owner and protected credential before retrying")
			}
			if err := advance("owner-confirmed"); err != nil {
				return err
			}
		case "owner-confirmed":
			if _, err := hostCall(ctx, run, "journal-check", nil, nil, nil); err == nil {
				return errors.New("a journal already exists; bootstrap requires independent empty storage")
			} else if !errors.Is(err, domain.ErrJournalMissing) {
				return errors.New("could not confirm that the initial journal is absent")
			}
			if err := runMutation(ctx, run, "journal-init", nil, nil, "", "owner-confirmed", "journal-pending", advance); err != nil {
				return err
			}
		case "journal-pending":
			if err := confirmJournal(ctx, cfg.journalNamespace, true, run); err != nil {
				if errors.Is(err, domain.ErrJournalMissing) {
					if err := advance("owner-confirmed"); err != nil {
						return err
					}
					continue
				}
				return err
			}
			if err := advance("journal-confirmed"); err != nil {
				return err
			}
		case "journal-conflict":
			return errors.New("journal initialization reported existing storage; inspect the journal before retrying")
		case "journal-confirmed":
			if err := runMutation(ctx, run, "policy-update", nil, cfg.policy, "", "journal-confirmed", "policy-pending", advance); err != nil {
				return err
			}
		case "policy-pending", "ready":
			if err := confirmJournal(ctx, cfg.journalNamespace, false, run); err != nil {
				return err
			}
			if err := confirmPolicy(ctx, cfg.project, input.Policy, run); err != nil {
				if receipt.Phase == "policy-pending" && errors.Is(err, domain.ErrPolicyMissing) {
					if err := advance("journal-confirmed"); err != nil {
						return err
					}
					continue
				}
				return err
			}
			if receipt.Phase == "ready" {
				return nil
			}
			return advance("ready")
		default:
			return errors.New("bootstrap checkpoint phase is invalid")
		}
	}
}

func inspectOwner(ctx context.Context, run hostCommand) (domain.OwnerIdentity, error) {
	var owner domain.OwnerIdentity
	out, err := hostCall(ctx, run, "owner-status", nil, nil, nil)
	if err != nil {
		return owner, err
	}
	if json.Unmarshal([]byte(out), &owner) != nil {
		return owner, errors.New("could not verify the graph owner")
	}
	return owner, nil
}

func matchesOwner(owner domain.OwnerIdentity, cfg config) bool {
	return owner.ID == cfg.ownerID && strings.EqualFold(owner.PublicKey, cfg.ownerKey)
}

func readPolicy(raw []byte, project string) (policyInput, error) {
	var input policyInput
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF ||
		input.ProjectID != project || input.ExpectedRevision != "" || !service.ValidPolicy(input.Policy) {
		return policyInput{}, errors.New("bootstrap requires a valid initial policy for the configured project")
	}
	if input.Policy.RawHistoryRetention == 0 {
		input.Policy.RawHistoryRetention = 90 * 24 * time.Hour
	}
	if input.Policy.InactiveTaskRetention == 0 {
		input.Policy.InactiveTaskRetention = 30 * 24 * time.Hour
	}
	if input.Policy.BackupRetention == 0 {
		input.Policy.BackupRetention = 30 * 24 * time.Hour
	}
	return input, nil
}

func runMutation(ctx context.Context, run hostCommand, op string, args []string, input []byte, sink, prior, pending string, advance func(string) error) error {
	before := func(ctx context.Context, action string, flags []string, body []byte, _ *os.File) (string, string, error) {
		if action != op {
			return run(ctx, action, flags, body, nil)
		}
		// hostCall checks readiness first. Persist intent immediately before dispatch.
		if err := advance(pending); err != nil {
			return "", "", err
		}
		var file *os.File
		if sink != "" {
			var err error
			file, err = os.OpenFile(sink, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0600)
			if err != nil {
				return "", "", err
			}
			if err := syncDir(filepath.Dir(sink)); err != nil {
				_ = file.Close()
				return "", "", err
			}
		}
		out, stderr, err := run(ctx, action, flags, body, file)
		if file != nil {
			syncErr := file.Sync()
			closeErr := file.Close()
			if syncErr != nil || closeErr != nil {
				return "", "", errors.New("could not sync protected credential")
			}
		}
		if err != nil && ctx.Err() == nil && out == "" {
			if isAdmissionRefusal(op, stderr) {
				if sink != "" {
					if err := clearEmptyCredential(sink); err != nil {
						return "", "", err
					}
				}
				if err := advance(prior); err != nil {
					return "", "", err
				}
			} else if op == "journal-init" && strings.HasPrefix(stderr, "journal-init: conflict: ") {
				if err := advance("journal-conflict"); err != nil {
					return "", "", err
				}
			}
		}
		return out, stderr, err
	}
	_, err := hostCall(ctx, before, op, args, input, nil)
	return err
}

func clearEmptyCredential(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != 0 {
		return errors.New("unexpected setup credential; inspect it before retrying")
	}
	return os.Remove(path)
}

func credentialPresent(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != 65 {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && hexCredential.Match(b)
}

func confirmJournal(ctx context.Context, namespace string, initial bool, run hostCommand) error {
	out, err := hostCall(ctx, run, "journal-check", nil, nil, nil)
	if errors.Is(err, domain.ErrJournalMissing) {
		return err
	}
	var barrier domain.JournalBarrier
	if err != nil || json.Unmarshal([]byte(out), &barrier) != nil || barrier.Namespace != namespace || barrier.Digest == "" || (initial && barrier.Sequence != 0) {
		return errors.New("journal outcome unconfirmed; inspect the independent journal before retrying")
	}
	return nil
}

func confirmPolicy(ctx context.Context, project string, expected domain.Policy, run hostCommand) error {
	query, err := json.Marshal(struct{ ProjectID string }{project})
	if err != nil {
		return err
	}
	out, err := hostCall(ctx, run, "policy", nil, query, nil)
	if errors.Is(err, domain.ErrPolicyMissing) {
		return err
	}
	var actual domain.Policy
	if err != nil || json.Unmarshal([]byte(out), &actual) != nil || !reflect.DeepEqual(actual, expected) {
		return errors.New("policy outcome unconfirmed or different; inspect the project policy before retrying")
	}
	return nil
}

func hostCall(ctx context.Context, run hostCommand, op string, args []string, input []byte, credential *os.File) (string, error) {
	for {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%s: timed out waiting for available graph host", op)
		}
		statusCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, _, err := run(statusCtx, "status", nil, nil, nil)
		cancel()
		if err == nil && supervisorReady(out) {
			opCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			out, stderr, err := run(opCtx, op, args, input, credential)
			timedOut := opCtx.Err() != nil
			cancel()
			if err == nil {
				return out, nil
			}
			if !timedOut && out == "" {
				switch strings.TrimSuffix(stderr, "\n") {
				case "journal-check: journal_missing":
					if op == "journal-check" {
						return "", domain.ErrJournalMissing
					}
				case "policy: policy_missing":
					if op == "policy" {
						return "", domain.ErrPolicyMissing
					}
				}
			}
			if timedOut || out != "" || !isAdmissionRefusal(op, stderr) {
				return "", fmt.Errorf("%s failed or its outcome is unknown; bootstrap state was preserved", op)
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("%s: timed out waiting for available graph host", op)
		case <-time.After(time.Second):
		}
	}
}

func isAdmissionRefusal(op, stderr string) bool {
	return strings.TrimSuffix(stderr, "\n") == op+": maintenance: admission refused; retry after the current maintenance operation completes"
}

func supervisorReady(raw string) bool {
	var response struct {
		Version int
		Code    string
		Status  struct {
			HostReady   bool
			Maintenance struct {
				Phase   string
				Active  *int
				Unknown *int
			}
		}
	}
	if json.Unmarshal([]byte(raw), &response) != nil || response.Version != 1 || response.Code != "ok" || !response.Status.HostReady {
		return false
	}
	m := response.Status.Maintenance
	return m.Active != nil && *m.Active == 0 && m.Unknown != nil && *m.Unknown == 0 &&
		(m.Phase == "bootstrap" || m.Phase == "recovering" || m.Phase == "open")
}

func saveCheckpoint(root, path string, state checkpoint) error {
	if err := writeCheckpoint(root, path, state); err != nil {
		return errors.New("cannot persist bootstrap checkpoint")
	}
	return nil
}

func writeCheckpoint(root, path string, state checkpoint) error {
	tmp, err := os.CreateTemp(root, ".state-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	defer func() { _ = tmp.Close() }()
	if err := json.NewEncoder(tmp).Encode(state); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(root)
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}
