// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package admin

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sync"

	"github.com/matharnica/vakt/internal/auth"
)

// /health and GET /auth/sso/methods are public and polled. They only need to
// know whether the user-interface OIDC row is usable (B-9: an active row whose
// secret does not open shows no SSO button). Opening the secret on every call
// would decrypt it for any anonymous caller as often as they like. The memo
// below remembers, per organisation, whether the secret opened for exactly one
// row content; it holds no secret. A saved change, a new secret or any edit of
// the row gives a new content and so a fresh check.

type oidcOpenEntry struct {
	key [sha256.Size]byte
	err error
}

type oidcOpenMemo struct {
	mu    sync.Mutex
	byOrg map[string]oidcOpenEntry
}

func newOIDCOpenMemo() *oidcOpenMemo {
	return &oidcOpenMemo{byOrg: map[string]oidcOpenEntry{}}
}

func (m *oidcOpenMemo) get(orgID string) (oidcOpenEntry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.byOrg[orgID]
	return e, ok
}

func (m *oidcOpenMemo) put(orgID string, e oidcOpenEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byOrg[orgID] = e
}

// oidcRowKey identifies the content that decides whether the row is usable.
func oidcRowKey(row *OrgOIDCConfig) [sha256.Size]byte {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(row.ProviderURL), []byte(row.ClientID), row.SecretEnc} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		h.Write(n[:])
		h.Write(part)
	}
	var v [8]byte
	binary.BigEndian.PutUint64(v[:], uint64(row.ConfigVersion))
	h.Write(v[:])
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

// OIDCAvailability is the auth.OIDCConfigSource for /health and
// GET /auth/sso/methods: the same answer as OIDCClientConfig (nil, nil when no
// active row; an error when the secret does not open), but the returned config
// carries NO client secret, and the secret is opened only when the row content
// changed since the last check. Never wire it into the login — the login needs
// the secret and uses OIDCClientConfig.
func (s *Service) OIDCAvailability(ctx context.Context, orgID string) (*auth.OIDCClientConfig, error) {
	row, err := s.repo.GetOrgOIDCConfig(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if row == nil || !row.Enabled {
		return nil, nil
	}
	key := oidcRowKey(row)
	e, ok := oidcOpenEntry{}, false
	if s.oidcMemo != nil {
		e, ok = s.oidcMemo.get(orgID)
	}
	if !ok || e.key != key {
		e = oidcOpenEntry{key: key}
		if _, oerr := s.openSecret(row.SecretEnc); oerr != nil {
			e.err = fmt.Errorf("oidc config: open client secret: %w", oerr)
		}
		if s.oidcMemo != nil {
			s.oidcMemo.put(orgID, e)
		}
	}
	if e.err != nil {
		return nil, e.err
	}
	return &auth.OIDCClientConfig{
		ProviderURL: row.ProviderURL,
		ClientID:    row.ClientID,
		JIT:         row.JITProvisioning,
		Version:     row.ConfigVersion,
	}, nil
}
