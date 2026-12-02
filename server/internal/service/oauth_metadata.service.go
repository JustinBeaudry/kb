package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
)

// OAuthClientMetadataFetcher reads a client ID metadata document. It returns
// the body and its remaining reuse lifetime. Zero requires a new fetch for
// each authorization. Any error means the client is not recognized.
type OAuthClientMetadataFetcher interface {
	FetchClientMetadata(ctx context.Context, clientID string) ([]byte, time.Duration, error)
}

const (
	clientMetadataMaxCache     = 24 * time.Hour
	clientMetadataCacheEntries = 128
)

// clientMetadata is what kb keeps from a validated document.
type clientMetadata struct {
	redirectURIs []string
	name         string
	expires      time.Time
}

// clientMetadataCache holds validated documents for their allowed lifetime,
// capped at 24 hours and a fixed number of clients, so a flood
// of client IDs cannot grow it without bound.
type clientMetadataCache struct {
	fetcher OAuthClientMetadataFetcher
	now     func() time.Time
	loading map[string]chan struct{}
	mu      sync.Mutex
	entries map[string]clientMetadata
}

// WithClientMetadata lets clients identify themselves with a client ID
// metadata document URL instead of a dynamic registration.
func (s *OAuthService) WithClientMetadata(fetcher OAuthClientMetadataFetcher) *OAuthService {
	if fetcher != nil {
		s.meta = &clientMetadataCache{
			fetcher: fetcher, now: s.now,
			entries: make(map[string]clientMetadata), loading: make(map[string]chan struct{}),
		}
	}
	return s
}

// metadataRegistration resolves a metadata document client ID to a
// registration for redirectURI, refreshing the stored registration so grants,
// token exchange and pruning treat it like any other. Until the document
// names redirectURI, errors are ErrUnauthorized and must not be redirected.
func (s *OAuthService) metadataRegistration(ctx context.Context, clientID, redirectURI string, now time.Time) (domain.OAuthRegistration, error) {
	if s.meta == nil || !domain.ValidClientMetadataURL(clientID) {
		return domain.OAuthRegistration{}, domain.ErrUnauthorized
	}
	meta, err := s.meta.get(ctx, clientID)
	if err != nil {
		return domain.OAuthRegistration{}, err
	}
	registered := slices.Index(meta.redirectURIs, redirectURI)
	if redirectURI == "" || registered < 0 {
		return domain.OAuthRegistration{}, domain.ErrUnauthorized
	}
	reg := domain.OAuthRegistration{ID: clientID, RedirectURIs: meta.redirectURIs, ClientName: meta.name, CreatedAt: now, ExpiresAt: now.Add(domain.OAuthRegistrationTTL)}
	err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := s.repo.PruneRegistrations(ctx, tx, now, oauthPruneBatch); err != nil {
			return err
		}
		return s.repo.PutMetadataRegistration(ctx, tx, reg, domain.MaxPendingOAuthRegistrations)
	})
	if errors.Is(err, domain.ErrBudget) {
		return domain.OAuthRegistration{}, &OAuthRedirectError{Code: "temporarily_unavailable", Description: "Too many apps are waiting for the owner. Try again later.", RedirectURI: meta.redirectURIs[registered]}
	}
	if err != nil {
		return domain.OAuthRegistration{}, err
	}
	return reg, nil
}

func (c *clientMetadataCache) get(ctx context.Context, clientID string) (clientMetadata, error) {
	for {
		if err := ctx.Err(); err != nil {
			return clientMetadata{}, err
		}
		c.mu.Lock()
		now := c.now()
		if entry, ok := c.entries[clientID]; ok && now.Before(entry.expires) {
			c.mu.Unlock()
			return entry, nil
		}
		if pending := c.loading[clientID]; pending != nil {
			c.mu.Unlock()
			// The publisher may forbid reuse. Check freshness again after the
			// fetch rather than handing its result directly to waiters.
			select {
			case <-ctx.Done():
				return clientMetadata{}, ctx.Err()
			case <-pending:
				continue
			}
		}
		delete(c.entries, clientID)
		pending := make(chan struct{})
		c.loading[clientID] = pending
		c.mu.Unlock()

		meta, err := c.fetch(ctx, clientID, now)
		c.mu.Lock()
		if err == nil && c.now().Before(meta.expires) {
			if len(c.entries) >= clientMetadataCacheEntries {
				c.evict(c.now())
			}
			c.entries[clientID] = meta
		}
		delete(c.loading, clientID)
		close(pending)
		c.mu.Unlock()
		return meta, err
	}
}

func (c *clientMetadataCache) fetch(ctx context.Context, clientID string, started time.Time) (clientMetadata, error) {
	body, maxAge, err := c.fetcher.FetchClientMetadata(ctx, clientID)
	if err != nil {
		return clientMetadata{}, domain.ErrUnauthorized
	}
	meta, err := parseClientMetadata(body, clientID)
	if err != nil {
		return clientMetadata{}, domain.ErrUnauthorized
	}
	if maxAge > 0 {
		meta.expires = started.Add(min(maxAge, clientMetadataMaxCache))
	}
	return meta, nil
}

// evict drops expired entries, or the one closest to expiry when none are.
func (c *clientMetadataCache) evict(now time.Time) {
	oldest := ""
	for id, e := range c.entries {
		if !now.Before(e.expires) {
			delete(c.entries, id)
			continue
		}
		if oldest == "" || e.expires.Before(c.entries[oldest].expires) {
			oldest = id
		}
	}
	if len(c.entries) >= clientMetadataCacheEntries && oldest != "" {
		delete(c.entries, oldest)
	}
}

type clientMetadataDocument struct {
	ClientID                string   `json:"client_id"`
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
}

// parseClientMetadata validates a document: one JSON object whose client_id
// is exactly the URL it was fetched from, with no shared secret, describing a
// public client kb could also accept by dynamic registration.
func parseClientMetadata(body []byte, clientID string) (clientMetadata, error) {
	var fields map[string]json.RawMessage
	if err := decodeOne(body, &fields); err != nil || fields == nil {
		return clientMetadata{}, domain.ErrInvalidClientMetadata
	}
	for _, secret := range []string{"client_secret", "client_secret_expires_at"} {
		if _, ok := fields[secret]; ok {
			return clientMetadata{}, domain.ErrInvalidClientMetadata
		}
	}
	var doc clientMetadataDocument
	if err := decodeOne(body, &doc); err != nil || doc.ClientID != clientID {
		return clientMetadata{}, domain.ErrInvalidClientMetadata
	}
	uris, name, err := validClientMetadata(OAuthRegistrationInput{
		RedirectURIs: doc.RedirectURIs, ClientName: doc.ClientName, TokenEndpointAuthMethod: doc.TokenEndpointAuthMethod,
		GrantTypes: doc.GrantTypes, ResponseTypes: doc.ResponseTypes,
	}, domain.MaxOAuthMetadataRedirectURIs)
	if err != nil {
		return clientMetadata{}, err
	}
	return clientMetadata{redirectURIs: uris, name: name}, nil
}

func decodeOne(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return domain.ErrInvalidClientMetadata
	}
	return nil
}
