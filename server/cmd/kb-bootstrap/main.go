package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func main() {
	var cfg config
	var policyPath string
	var apply bool
	flag.StringVar(&cfg.installationID, "installation-id", "", "expected installation identifier")
	flag.StringVar(&cfg.ownerID, "owner-id", "", "owner identifier")
	flag.StringVar(&cfg.ownerKey, "owner-public-key", "", "owner's public signing key")
	flag.StringVar(&cfg.project, "kb-project", "", "initial KB project")
	flag.StringVar(&policyPath, "policy-file", "-", "initial policy JSON file, or - for stdin")
	flag.StringVar(&cfg.credentialPath, "credential-file", "", "protected host credential path")
	flag.BoolVar(&apply, "apply", false, "initialize the selected graph host")
	flag.Parse()
	if !apply || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "kb-bootstrap requires --apply and explicit target arguments")
		os.Exit(2)
	}
	cfg.hostInstallationID = os.Getenv("KB_INSTALLATION_ID")
	cfg.journalNamespace = os.Getenv("KB_JOURNAL_NAMESPACE")
	root := os.Getenv("KB_SUPERVISOR_ROOT")
	if root == "" {
		root = "/data/kb"
	}
	cfg.root = filepath.Join(root, "bootstrap")
	if cfg.credentialPath == "" {
		cfg.credentialPath = filepath.Join(cfg.root, "credential")
	}
	raw, err := loadPolicy(policyPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	cfg.policy = raw
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if err := bootstrap(ctx, cfg, runHost); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("kb bootstrap complete")
}

func loadPolicy(path string) ([]byte, error) {
	const maxPolicyBytes = 64 * 1024
	var input io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("could not open initial policy")
		}
		defer func() { _ = f.Close() }()
		input = f
	}
	raw, err := io.ReadAll(io.LimitReader(input, maxPolicyBytes+1))
	if err != nil || len(raw) > maxPolicyBytes {
		return nil, fmt.Errorf("could not read bounded initial policy")
	}
	return raw, nil
}

func runHost(ctx context.Context, op string, args []string, input []byte, credential *os.File) (string, string, error) {
	command := "/usr/local/bin/kb-admin"
	if op == "status" {
		command = "/usr/local/bin/kb-supervisor"
	}
	cmd := exec.CommandContext(ctx, command, append([]string{op}, args...)...)
	cmd.Stdin = bytes.NewReader(input)
	if credential != nil {
		cmd.ExtraFiles = []*os.File{credential}
	}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	return out.String(), stderr.String(), err
}
