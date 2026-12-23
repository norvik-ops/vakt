// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package admin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/auth"
	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/shared/audit"
	"github.com/matharnica/vakt/internal/shared/notify"
)

// OIDC per user interface (story sso-lauffaehig, Schritt 6 / Teil B).
//
// With Teil B the root of trust for OIDC moves from the .env (file access on the
// server) to an admin account. A taken-over admin account could otherwise
// silently point the login at its own identity provider and take over every
// account through the e-mail link. Every save therefore needs a fresh
// re-authentication (B-10), writes an audit entry (B-11), mails all admins
// (B-12) and raises the configuration version the login binds its state to
// (B-4, B-13). Deactivating shows which source applies afterwards (B-14).

// ReauthVerifier confirms the actor before a save: the password if the account
// has one, else a TOTP set up before sessionStart; failed attempts counted into
// the login lockout of ip. auth.Service.VerifyReauth.
type ReauthVerifier func(ctx context.Context, userID, ip string, sessionStart time.Time, password, totpCode string) error

// OIDCChangeMailer delivers the admin notice. notify.Service satisfies it; tests
// pass a recorder.
type OIDCChangeMailer interface {
	Notify(ctx context.Context, msg notify.Message) error
}

// WithOIDCEnvironment hands the service the CASDOOR_* environment and the
// frontend URL (env_configured, effective_source, redirect_uri).
func (s *Service) WithOIDCEnvironment(cfg *config.Config) *Service {
	s.oidcEnv = cfg
	return s
}

// WithReauthVerifier wires the re-authentication every OIDC save needs (B-10).
func (s *Service) WithReauthVerifier(v ReauthVerifier) *Service {
	s.reauth = v
	return s
}

// WithOIDCChangeMailer replaces the admin notice channel (tests).
func (s *Service) WithOIDCChangeMailer(m OIDCChangeMailer) *Service {
	s.oidcMailer = m
	return s
}

// Errors of SaveOIDCConfig that are the admin's input, not a server fault.
var (
	// ErrOIDCSecretRequired: a new configuration, or a change of the provider
	// URL, needs the secret entered again — never the stored one reused.
	ErrOIDCSecretRequired = errors.New("oidc config: client_secret is required for a new configuration or a new provider URL")
	// ErrOIDCInvalidProviderURL: the provider URL is not an http(s) URL with a
	// host, carries credentials, query or fragment, or names an address no
	// identity provider has (link-local such as 169.254.169.254, multicast,
	// unspecified).
	ErrOIDCInvalidProviderURL = errors.New("oidc config: invalid provider URL")
	// ErrOIDCConcurrentCreate: two first saves for the same organisation ran at
	// the same time; the other one won. Nothing of this one was written.
	ErrOIDCConcurrentCreate = errors.New("oidc config: created concurrently by another save")
)

// OIDCConfigView is GET /admin/org/oidc-config (B-5). The secret never appears.
type OIDCConfigView struct {
	Configured      bool       `json:"configured"`
	ProviderURL     string     `json:"provider_url"`
	ClientID        string     `json:"client_id"`
	Enabled         bool       `json:"enabled"`
	JITProvisioning bool       `json:"jit_provisioning"`
	ConfigVersion   int64      `json:"config_version"`
	UpdatedAt       *time.Time `json:"updated_at,omitempty"`
	// EnvConfigured: CASDOOR_URL, _CLIENT_ID and _CLIENT_SECRET are all set.
	EnvConfigured bool `json:"env_configured"`
	// EnvProviderURL: CASDOOR_URL when EnvConfigured (B-14 text), else empty.
	EnvProviderURL string `json:"env_provider_url"`
	// EffectiveSource: the source the next login uses — ui, env or none.
	EffectiveSource string `json:"effective_source"`
	// RedirectURI: the URI to register in Casdoor.
	RedirectURI string `json:"redirect_uri"`
}

// OIDCConfigInput is one save of the OIDC configuration. ClientSecret empty
// keeps the stored secret. CurrentPassword or TOTPCode confirm the actor.
type OIDCConfigInput struct {
	ProviderURL     string
	ClientID        string
	ClientSecret    string
	Enabled         bool
	JITProvisioning bool
	CurrentPassword string
	TOTPCode        string
}

// OIDCActor is who saves: for the re-authentication, the audit entry and the
// admin notice.
type OIDCActor struct {
	UserID string
	Email  string
	IP     string
	// SessionStart is the sign-in time of the actor's session (auth.Claims.AuthTime).
	// A TOTP set up after it does not count for the re-authentication.
	SessionStart time.Time
}

// GetOIDCConfigView returns the admin view of the organisation's OIDC
// configuration, including which source the login uses now.
func (s *Service) GetOIDCConfigView(ctx context.Context, orgID string) (*OIDCConfigView, error) {
	row, err := s.repo.GetOrgOIDCConfig(ctx, orgID)
	if err != nil {
		return nil, err
	}
	return s.oidcView(row), nil
}

func (s *Service) oidcView(row *OrgOIDCConfig) *OIDCConfigView {
	envConfigured, envURL := auth.EnvOIDCSummary(s.oidcEnv)
	v := &OIDCConfigView{EnvConfigured: envConfigured, EnvProviderURL: envURL}
	if s.oidcEnv != nil {
		v.RedirectURI = auth.OIDCRedirectURI(s.oidcEnv)
	}
	if row != nil {
		updated := row.UpdatedAt
		v.Configured = true
		v.ProviderURL = row.ProviderURL
		v.ClientID = row.ClientID
		v.Enabled = row.Enabled
		v.JITProvisioning = row.JITProvisioning
		v.ConfigVersion = row.ConfigVersion
		v.UpdatedAt = &updated
	}
	v.EffectiveSource = effectiveOIDCSource(row != nil && row.Enabled, envConfigured)
	return v
}

// effectiveOIDCSource mirrors the login's order (story 5.4): an active
// user-interface row, else a complete environment, else none.
func effectiveOIDCSource(uiActive, envConfigured bool) string {
	switch {
	case uiActive:
		return auth.OIDCSourceUI
	case envConfigured:
		return auth.OIDCSourceEnv
	default:
		return auth.OIDCSourceNone
	}
}

// OIDCClientConfig is the auth.OIDCConfigSource of the user interface: the
// active row of orgID with its secret opened through openSecret (enc:adm1: and
// both legacy formats). nil, nil when there is no row or it is disabled. A row
// whose secret does not open is an error — the login then refuses with
// sso_unavailable instead of falling back to CASDOOR_* (B-9).
func (s *Service) OIDCClientConfig(ctx context.Context, orgID string) (*auth.OIDCClientConfig, error) {
	row, err := s.repo.GetOrgOIDCConfig(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if row == nil || !row.Enabled {
		return nil, nil
	}
	plain, err := s.openSecret(row.SecretEnc)
	if err != nil {
		return nil, fmt.Errorf("oidc config: open client secret: %w", err)
	}
	return &auth.OIDCClientConfig{
		ProviderURL:  row.ProviderURL,
		ClientID:     row.ClientID,
		ClientSecret: string(plain),
		JIT:          row.JITProvisioning,
		Version:      row.ConfigVersion,
	}, nil
}

// oidcChange describes a saved change — for the audit entry and the notice.
// It never carries the secret, only whether it changed.
type oidcChange struct {
	OldVersion      int64
	NewVersion      int64
	Fields          []string
	SecretChanged   bool
	Enabled         bool
	ProviderURL     string
	EffectiveSource string
}

// SaveOIDCConfig stores the organisation's OIDC configuration (create, change,
// enable, disable — there is no other write path).
//
//  1. The provider URL is checked (ErrOIDCInvalidProviderURL).
//  2. The actor re-authenticates (B-10). A failure is returned unchanged
//     (auth.ErrReauthRequired, auth.ErrReauthNoFactor, auth.ErrReauthSessionTooOld,
//     auth.ErrReauthLocked,
//     auth.ErrLockoutCheckUnavailable); nothing is written, the version stays.
//  3. Row locked, change written, config_version raised by exactly 1 — one
//     transaction (B-13). A save that changes nothing writes nothing.
//  4. After the commit: audit entry (B-11) and a notice to every admin (B-12).
//     A failed notice is logged and does not undo the change.
func (s *Service) SaveOIDCConfig(ctx context.Context, orgID string, actor OIDCActor, in OIDCConfigInput) (*OIDCConfigView, error) {
	providerURL, err := normalizeOIDCProviderURL(ctx, in.ProviderURL)
	keepStoredURL := false
	if err != nil {
		if in.Enabled {
			return nil, err
		}
		// Disabling must work for a row saved before these URL rules (with a
		// query, plain http to a public host …). Such a URL is accepted only
		// verbatim as stored, and only to switch the row off.
		providerURL, keepStoredURL = strings.TrimSpace(in.ProviderURL), true
	}
	clientID := strings.TrimSpace(in.ClientID)
	secret := strings.TrimSpace(in.ClientSecret)

	if s.reauth == nil {
		return nil, errors.New("oidc config: re-authentication not wired — refusing to save")
	}
	if err := s.reauth(ctx, actor.UserID, actor.IP, actor.SessionStart, in.CurrentPassword, in.TOTPCode); err != nil {
		return nil, err
	}

	change, row, err := s.writeOIDCConfig(ctx, orgID, oidcConfigWrite{
		ProviderURL: providerURL, ClientID: clientID,
		Enabled: in.Enabled, JITProvisioning: in.JITProvisioning,
	}, secret, keepStoredURL)
	if err != nil {
		return nil, err
	}
	if change != nil {
		s.recordOIDCChange(ctx, orgID, actor, *change)
	}
	return s.oidcView(row), nil
}

// writeOIDCConfig runs step 3 of SaveOIDCConfig. It returns the change (nil when
// nothing changed) and the row as stored afterwards.
//
// keepStoredURL: w.ProviderURL failed the URL rules and is accepted only if it
// is exactly the stored one (disabling an old row, see SaveOIDCConfig).
func (s *Service) writeOIDCConfig(ctx context.Context, orgID string, w oidcConfigWrite, secret string, keepStoredURL bool) (change *oidcChange, row *OrgOIDCConfig, err error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("oidc config: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op after Commit

	old, err := lockOrgOIDCConfig(ctx, tx, orgID)
	if err != nil {
		return nil, nil, err
	}
	// A stored secret belongs to the provider it was entered for. Carrying it
	// over to a new provider URL would hand it to whoever runs that URL on the
	// next login — also when the row is saved disabled, because a later
	// "enable" needs no URL change and so no secret.
	if keepStoredURL && (old == nil || old.ProviderURL != w.ProviderURL) {
		return nil, nil, ErrOIDCInvalidProviderURL
	}
	sameURL := old != nil && sameProviderURL(ctx, old.ProviderURL, w.ProviderURL)
	if secret == "" && !sameURL {
		return nil, nil, ErrOIDCSecretRequired
	}

	c := oidcChange{Enabled: w.Enabled, ProviderURL: w.ProviderURL}
	if old == nil {
		c.Fields = []string{"provider_url", "client_id", "enabled", "jit_provisioning"}
		c.SecretChanged = true
	} else {
		c.OldVersion = old.ConfigVersion
		if !sameURL {
			c.Fields = append(c.Fields, "provider_url")
		}
		if old.ClientID != w.ClientID {
			c.Fields = append(c.Fields, "client_id")
		}
		if old.Enabled != w.Enabled {
			c.Fields = append(c.Fields, "enabled")
		}
		if old.JITProvisioning != w.JITProvisioning {
			c.Fields = append(c.Fields, "jit_provisioning")
		}
		if secret != "" {
			// Unreadable old secret counts as changed: the new one replaces it.
			stored, openErr := s.openSecret(old.SecretEnc)
			c.SecretChanged = openErr != nil || !bytes.Equal(stored, []byte(secret))
		}
		if len(c.Fields) == 0 && !c.SecretChanged {
			return nil, old, nil // nothing to save — no version, no audit, no mail
		}
	}
	if c.SecretChanged {
		if len(s.masterKey) == 0 {
			return nil, nil, errors.New("oidc config: VAKT_SECRET_KEY not configured; refusing to store client_secret without encryption")
		}
		// Sealed with the derived admin sub-key (marker enc:adm1:).
		if w.SecretEnc, err = s.sealSecret([]byte(secret)); err != nil {
			return nil, nil, fmt.Errorf("oidc config: encrypt secret: %w", err)
		}
	}

	if old == nil {
		c.NewVersion, err = insertOrgOIDCConfig(ctx, tx, orgID, w)
	} else {
		c.NewVersion, err = updateOrgOIDCConfig(ctx, tx, orgID, w)
	}
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("oidc config: commit: %w", err)
	}

	row, err = s.repo.GetOrgOIDCConfig(ctx, orgID)
	if err != nil {
		return nil, nil, err
	}
	envConfigured, _ := auth.EnvOIDCSummary(s.oidcEnv)
	c.EffectiveSource = effectiveOIDCSource(w.Enabled, envConfigured)
	return &c, row, nil
}

// recordOIDCChange writes the audit entry (B-11) and mails every active admin
// of the organisation (B-12). Neither carries the secret or the client ID.
func (s *Service) recordOIDCChange(ctx context.Context, orgID string, actor OIDCActor, c oidcChange) {
	if actor.Email == "" {
		email, err := s.repo.UserEmail(ctx, actor.UserID)
		if err != nil {
			log.Warn().Err(err).Str("user_id", actor.UserID).Msg("oidc config: actor e-mail not found — audit and notice name the user ID")
		}
		actor.Email = email
	}
	fields := strings.Join(c.Fields, ",")
	audit.Write(ctx, s.db, audit.WriteEntry{
		OrgID:        orgID,
		UserID:       actor.UserID,
		UserEmail:    actor.Email,
		Action:       "oidc_config_updated",
		ResourceType: "admin/oidc-config",
		ResourceID:   orgID,
		Details: map[string]string{
			"old_version":      strconv.FormatInt(c.OldVersion, 10),
			"new_version":      strconv.FormatInt(c.NewVersion, 10),
			"changed_fields":   fields,
			"secret_changed":   strconv.FormatBool(c.SecretChanged),
			"enabled":          strconv.FormatBool(c.Enabled),
			"effective_source": c.EffectiveSource,
		},
		IPAddress: actor.IP,
	})

	mailer := s.oidcMailer
	if mailer == nil && s.notifySvc != nil {
		mailer = s.notifySvc
	}
	if mailer == nil {
		log.Error().Str("org_id", orgID).Msg("oidc config: change saved, but no notification service wired — admins not notified")
		return
	}
	admins, err := s.repo.ListActiveAdminEmails(ctx, orgID)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("oidc config: change saved, admin recipients could not be loaded — admins not notified")
		return
	}
	subject, body := oidcChangeNotice(actor, c, time.Now())
	sent := 0
	for _, to := range admins {
		if err := mailer.Notify(ctx, notify.Message{
			Title: subject, Body: body, OrgID: orgID, Channel: notify.ChannelEmail, Target: to,
		}); err != nil {
			log.Error().Err(err).Str("org_id", orgID).Msg("oidc config: change saved, admin notice failed for one recipient")
			continue
		}
		sent++
	}
	if sent == 0 {
		log.Error().Str("org_id", orgID).Int("recipients", len(admins)).Msg("oidc config: change saved, but no admin notice could be queued")
	}
}

// oidcChangeNotice is the text of the admin notice (B-12): who, when, what —
// never the secret, never the client ID.
func oidcChangeNotice(actor OIDCActor, c oidcChange, at time.Time) (subject, body string) {
	who := actor.Email
	if who == "" {
		who = actor.UserID
	}
	fields := append([]string(nil), c.Fields...)
	if c.SecretChanged {
		fields = append(fields, "client_secret")
	}
	sort.Strings(fields)
	state := "deaktiviert"
	if c.Enabled {
		state = "aktiv"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Die SSO-Anmeldung per OIDC wurde in Vakt geändert.\n\n")
	fmt.Fprintf(&b, "Geändert von: %s\n", who)
	fmt.Fprintf(&b, "Zeitpunkt: %s\n", at.UTC().Format("2006-01-02 15:04:05 UTC"))
	fmt.Fprintf(&b, "Geänderte Felder: %s\n", strings.Join(fields, ", "))
	fmt.Fprintf(&b, "Identitätsanbieter (Casdoor-URL): %s\n", c.ProviderURL)
	fmt.Fprintf(&b, "Konfiguration aus der Oberfläche: %s\n", state)
	fmt.Fprintf(&b, "Danach wirksame Quelle: %s\n", c.EffectiveSource)
	fmt.Fprintf(&b, "Version: %d → %d\n\n", c.OldVersion, c.NewVersion)
	fmt.Fprintf(&b, "Wenn Sie diese Änderung nicht erwartet haben, prüfen Sie sofort Einstellungen → Zugriff & SSO und das Audit-Protokoll.\n")
	return "Vakt: SSO-Konfiguration (OIDC) geändert", b.String()
}

// sameProviderURL reports whether a stored provider URL and a normalized new
// one name the same provider. A row stored before normalization may still end
// in "/"; that alone is not a new provider and needs no new secret.
func sameProviderURL(ctx context.Context, stored, normalized string) bool {
	if stored == normalized {
		return true
	}
	n, err := normalizeOIDCProviderURL(ctx, stored)
	return err == nil && n == normalized
}

// oidcPlainHTTPTimeout bounds the DNS lookup behind the plain-http check.
const oidcPlainHTTPTimeout = 3 * time.Second

// oidcPlainHTTPAllowed reports whether host may be reached over plain http:
// only if it is, or resolves only to, loopback or private addresses (Casdoor
// in the same Docker network or LAN). Over the public internet the client
// secret and the tokens would travel readable, so https is required there.
// A failed lookup is not allowed. The check runs at save time; a later DNS
// change is not re-checked per scheme at login (open, see PR #370).
func oidcPlainHTTPAllowed(ctx context.Context, host string) bool {
	local := func(ip net.IP) bool { return ip.IsLoopback() || ip.IsPrivate() }
	if ip := net.ParseIP(host); ip != nil {
		return local(ip)
	}
	ctx, cancel := context.WithTimeout(ctx, oidcPlainHTTPTimeout)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return false
	}
	for _, a := range addrs {
		if !local(a.IP) {
			return false
		}
	}
	return true
}

// normalizeOIDCProviderURL checks the provider URL an admin enters: http or
// https, a host, no credentials, no query, no fragment, and not an IP literal
// in a range no identity provider has. Private and loopback addresses stay
// allowed — Casdoor usually runs next to Vakt; plain http only for those
// (oidcPlainHTTPAllowed). The login re-checks the resolved address at dial
// time (auth.oidcDialContext). Returns the URL without a trailing slash.
func normalizeOIDCProviderURL(ctx context.Context, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.ParseRequestURI(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(trimmed, "#") {
		return "", ErrOIDCInvalidProviderURL
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil &&
		(ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()) {
		return "", ErrOIDCInvalidProviderURL
	}
	if u.Scheme == "http" && !oidcPlainHTTPAllowed(ctx, u.Hostname()) {
		return "", ErrOIDCInvalidProviderURL
	}
	return strings.TrimRight(trimmed, "/"), nil
}
