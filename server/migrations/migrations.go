// Package migrations embeds the authoritative initial graph schema.
package migrations

import _ "embed"

// Identity is idempotent and must finish before accepting service traffic.
//
//go:embed 001_identity.cypher
var Identity string

//go:embed 002_clients.cypher
var Clients string

//go:embed 003_jobs.cypher
var Jobs string

//go:embed 004_evidence.cypher
var Evidence string

//go:embed 005_memory.cypher
var Memory string

//go:embed 006_verification.cypher
var Verification string

//go:embed 007_decisions.cypher
var Decisions string

//go:embed 008_dreaming.cypher
var Dreaming string

//go:embed 009_lifecycle.cypher
var Lifecycle string

//go:embed 010_lessons.cypher
var Lessons string

// SupersedeBackfill retires verified project revisions that predate automatic
// supersession, keeping the newest published revision of each claim verified.
// It is idempotent and reruns on every schema initialization.
//
//go:embed 011_supersede_backfill.cypher
var SupersedeBackfill string

// Access holds the access audit rollup schema.
//
//go:embed 012_access.cypher
var Access string

// OwnerKeys holds the retired owner key history.
//
//go:embed 013_owner_keys.cypher
var OwnerKeys string

// OAuth holds dynamic client registrations for OAuth grants.
//
//go:embed 014_oauth.cypher
var OAuth string

// OAuthRequests holds OAuth grant requests waiting for the owner.
//
//go:embed 015_oauth_requests.cypher
var OAuthRequests string

// OAuthGrants holds approved OAuth grants and their refresh token digests.
//
//go:embed 016_oauth_grants.cypher
var OAuthGrants string

// OwnerJudgmentReview indexes owner judgments by signing key and recorded
// time, and backfills both on judgments written before kb kept them.
//
//go:embed 017_owner_judgment_review.cypher
var OwnerJudgmentReview string

//go:embed 018_clips.cypher
var Clips string

// OAuthUsedRefreshGrant is a rebuildable lookup index. It does not alter
// the stored grant format or the supervisor's archive compatibility digest.
//
//go:embed 019_oauth_used_refresh_grant.cypher
var OAuthUsedRefreshGrant string
