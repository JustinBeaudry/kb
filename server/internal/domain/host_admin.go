package domain

import (
	"encoding/json"
	"os"
)

// MaxAdminInputBytes bounds owner input to kb-admin: a whole-note claim of
// MaxClaimTextBytes, with room for worst-case JSON escaping (six bytes per
// byte) and the rest of the input.
const MaxAdminInputBytes = 8 << 20

// Host IPC contains public options and bounded owner-requested input only.
type HostAdminOptions struct {
	OwnerID      string `json:"owner_id,omitempty"`
	PublicKey    string `json:"public_key,omitempty"`
	ProjectID    string `json:"project_id,omitempty"`
	Role         string `json:"role,omitempty"`
	Capabilities string `json:"capabilities,omitempty"`
	ClientID     string `json:"client_id,omitempty"`
	After        string `json:"after,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Preview      bool   `json:"preview,omitempty"`
	TTL          string `json:"ttl,omitempty"`
	Since        string `json:"since,omitempty"`
	Code         string `json:"code,omitempty"`
	Signer       string `json:"signer,omitempty"`
	Capability   string `json:"capability,omitempty"`
}

// HostAdminIssuesCredential reports whether an action mints a bearer, which
// is written only to a protected credential descriptor, never to output.
func HostAdminIssuesCredential(action string) bool {
	return action == "setup" || action == "enroll" || action == "rotate"
}

type HostAdminRequest struct {
	Version   int              `json:"version"`
	RequestID string           `json:"request_id"`
	Action    string           `json:"action"`
	Options   HostAdminOptions `json:"options"`
	InputJSON json.RawMessage  `json:"input_json,omitempty"`
}
type HostAdminResult struct {
	RequestID   string `json:"request_id"`
	OperationID string `json:"operation_id,omitempty"`
	Code        string `json:"code"`
	Stage       string `json:"stage"`
	ResultJSON  []byte `json:"result_json,omitempty"`
	Completed   bool   `json:"completed"`
}

// HostAdminFiles carries borrowed descriptors, never file paths.
type HostAdminFiles struct{ CredentialSink *os.File }
