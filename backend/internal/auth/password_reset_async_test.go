// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

// Regression tests for the password-reset user enumeration via response time.
//
// Before the fix POST /auth/password-reset/request answered an unknown address
// in ~2 ms but a known one only after the token insert and the SMTP round-trip
// (0.80 s measured against a slow SMTP peer). The body was identical, the
// duration was not. The handler now hands the work to StartPasswordReset and
// answers at once, so status, body and timing match for both cases.

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/matharnica/vakt/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sentResetMail is one call to the recording mailer.
type sentResetMail struct {
	to   string
	link string
}

// slowRecordingMailer stands in for SMTP: it records the mail and takes delay,
// like the slow SMTP peer used in the original measurement.
func slowRecordingMailer(delay time.Duration, out chan<- sentResetMail) resetMailerFunc {
	return func(_ context.Context, _, _, _, _, _, to, resetLink, _ string) error {
		time.Sleep(delay)
		out <- sentResetMail{to: to, link: resetLink}
		return nil
	}
}

func postResetRequest(t *testing.T, e *echo.Echo, email string) (code int, body string, took time.Duration) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/password-reset/request",
		strings.NewReader(fmt.Sprintf(`{"email":%q}`, email)))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	start := time.Now()
	e.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String(), time.Since(start)
}

func resetTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dbURL := os.Getenv("VAKT_DB_URL")
	if dbURL == "" {
		t.Skip("VAKT_DB_URL not set — the reset timing test needs a migrated Postgres")
	}
	pool, err := pgxpool.New(t.Context(), dbURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// TestPasswordResetRequest_SameResponseForKnownAndUnknownAccount is the
// end-to-end regression guard: real route, real DB, mailer slower than the
// timing budget. Both answers must be identical and fast, and the known
// account must still receive its reset mail in the background.
func TestPasswordResetRequest_SameResponseForKnownAndUnknownAccount(t *testing.T) {
	pool := resetTestDB(t)
	ctx := t.Context()

	known := fmt.Sprintf("reset-timing-%d@example.com", time.Now().UnixNano())
	unknown := "nobody-" + known
	var userID string
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO users (email, display_name, role, is_active)
		VALUES ($1, 'Reset Timing', 'viewer', TRUE)
		RETURNING id::text`, known).Scan(&userID))
	t.Cleanup(func() {
		_, _ = pool.Exec(context.WithoutCancel(ctx), `DELETE FROM password_reset_tokens WHERE user_id = $1::uuid`, userID)
		_, _ = pool.Exec(context.WithoutCancel(ctx), `DELETE FROM users WHERE id = $1::uuid`, userID)
	})

	const smtpDelay = 800 * time.Millisecond
	mails := make(chan sentResetMail, 4)
	svc := NewService(pool, nil, mustInternalKey(t))
	svc.resetMailer = slowRecordingMailer(smtpDelay, mails)

	e := echo.New()
	Register(e.Group("/auth"), NewHandler(svc, &config.Config{
		FrontendURL: "https://vakt.example",
		SMTPHost:    "smtp.invalid",
	}), nil, SSOLimiters{})

	kCode, kBody, kTook := postResetRequest(t, e, known)
	uCode, uBody, uTook := postResetRequest(t, e, unknown)

	assert.Equal(t, http.StatusOK, kCode)
	assert.Equal(t, uCode, kCode, "status must not depend on whether the account exists")
	assert.Equal(t, uBody, kBody, "body must not depend on whether the account exists")
	// The known-account answer must not wait for the mail any more. 200 ms is
	// far below the 800 ms SMTP delay and far above a plain JSON answer.
	assert.Less(t, kTook, 200*time.Millisecond, "known account answered after %s — still waits for account-dependent work", kTook)
	assert.Less(t, uTook, 200*time.Millisecond)

	select {
	case m := <-mails:
		assert.Equal(t, known, m.to)
		assert.True(t, strings.HasPrefix(m.link, "https://vakt.example/auth/reset-password?token="), "unexpected link %q", m.link)
	case <-time.After(5 * time.Second):
		t.Fatal("known account received no reset mail — the background delivery did not run")
	}
	select {
	case m := <-mails:
		t.Fatalf("unexpected second mail to %q — the unknown address must not get one", m.to)
	case <-time.After(smtpDelay + 300*time.Millisecond):
	}

	var tokens int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM password_reset_tokens WHERE user_id = $1::uuid`, userID).Scan(&tokens))
	assert.Equal(t, 1, tokens, "exactly one reset token must be stored for the known account")
}

// TestPasswordResetRequest_ResponseWithoutDatabase pins the response contract
// without a database: valid and invalid addresses get the same 200 body, and
// the handler never waits for the background work.
func TestPasswordResetRequest_ResponseWithoutDatabase(t *testing.T) {
	svc := NewService(nil, nil, mustInternalKey(t))
	e := echo.New()
	Register(e.Group("/auth"), NewHandler(svc, &config.Config{}), nil, SSOLimiters{})

	code1, body1, _ := postResetRequest(t, e, "someone@example.com")
	code2, body2, _ := postResetRequest(t, e, "not-an-email")
	assert.Equal(t, http.StatusOK, code1)
	assert.Equal(t, code1, code2)
	assert.JSONEq(t, `{"status":"ok"}`, body1)
	assert.Equal(t, body1, body2)
}

// TestStartPasswordReset_DropsInsteadOfBlockingWhenPoolsAreFull guards both
// caps: blocking on a full pool would put the timing signal back, and a
// dropped delivery must be counted and must not store a token.
func TestStartPasswordReset_DropsInsteadOfBlockingWhenPoolsAreFull(t *testing.T) {
	svc := NewService(nil, nil, mustInternalKey(t))
	for range cap(svc.resetLookups) {
		svc.resetLookups <- struct{}{}
	}
	for range cap(svc.resetSends) {
		svc.resetSends <- struct{}{}
	}
	before := PasswordResetDropped()

	done := make(chan struct{})
	go func() {
		svc.StartPasswordReset(t.Context(), PasswordResetRequest{Email: "a@example.com"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("StartPasswordReset blocked on a full lookup pool")
	}
	assert.Len(t, svc.resetLookups, cap(svc.resetLookups), "a dropped request must not take or free a slot")

	// db is nil: reaching the token insert would panic, so a nil return proves
	// the delivery was dropped before any token was minted.
	require.NoError(t, svc.resetDeliver(t.Context(), "u", PasswordResetRequest{Email: "a@example.com"}))
	assert.Len(t, svc.resetSends, cap(svc.resetSends))
	assert.Equal(t, before+2, PasswordResetDropped(), "both drops must be counted")
}

// TestStartPasswordReset_PanickingLookupReleasesSlot: safego recovers a panic,
// but a slot released only on the normal path would stay taken, and after
// resetMaxLookups such panics every reset would be dropped silently.
func TestStartPasswordReset_PanickingLookupReleasesSlot(t *testing.T) {
	svc := NewService(nil, nil, mustInternalKey(t))
	var calls atomic.Int32
	svc.resetLookupOverride = func(context.Context, string) (string, bool, error) {
		calls.Add(1)
		panic("lookup exploded")
	}

	svc.StartPasswordReset(t.Context(), PasswordResetRequest{Email: "a@example.com"})

	require.Eventually(t, func() bool { return calls.Load() == 1 }, 2*time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool { return len(svc.resetLookups) == 0 }, 2*time.Second, 5*time.Millisecond,
		"lookup slot still taken after a panic — the pool leaks one slot per panic")
}

// hangingSMTP accepts connections and never answers — a stuck mail server.
func hangingSMTP(t *testing.T) (host, port string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var conns []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	host, port, err = net.SplitHostPort(ln.Addr().String())
	require.NoError(t, err)
	return host, port
}

// TestSendPasswordResetEmail_HonoursDeadline: smtp.SendMail had no context, so
// a server that never answers blocked the sender (and its slot) forever.
func TestSendPasswordResetEmail_HonoursDeadline(t *testing.T) {
	host, port := hangingSMTP(t)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := sendPasswordResetEmail(ctx, host, port, "", "", "", "to@example.com", "https://x/link", "de")
	require.Error(t, err)
	assert.Less(t, time.Since(start), 2*time.Second, "sender ignored the context deadline")
}

// fakeSMTP is a minimal SMTP server that accepts one mail and hands the DATA
// section to the test. It offers no extensions (no STARTTLS, no AUTH).
func fakeSMTP(t *testing.T) (host, port string, got <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	out := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		w := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
		w("220 fake ESMTP")
		var data strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				w("250 fake")
			case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
				w("250 OK")
			case cmd == "DATA":
				w("354 go ahead")
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if l == ".\r\n" {
						break
					}
					data.WriteString(l)
				}
				out <- data.String()
				w("250 queued")
			case cmd == "QUIT":
				w("221 bye")
				return
			default:
				w("502 unknown")
			}
		}
	}()
	host, port, err = net.SplitHostPort(ln.Addr().String())
	require.NoError(t, err)
	return host, port, out
}

// TestSendPasswordResetEmail_DeliversViaSMTP checks the hand-rolled client
// still speaks SMTP end to end (it replaced smtp.SendMail).
func TestSendPasswordResetEmail_DeliversViaSMTP(t *testing.T) {
	host, port, got := fakeSMTP(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	require.NoError(t, sendPasswordResetEmail(ctx, host, port, "", "", "", "to@example.com", "https://x/link", "en"))
	select {
	case data := <-got:
		assert.Contains(t, data, "To: to@example.com")
		assert.Contains(t, data, "https://x/link")
	case <-time.After(2 * time.Second):
		t.Fatal("fake SMTP received no DATA")
	}
}

// TestSendPasswordResetEmail_RejectsCRLFInEnvelope keeps the guard that
// smtp.SendMail had on envelope addresses.
func TestSendPasswordResetEmail_RejectsCRLFInEnvelope(t *testing.T) {
	err := sendPasswordResetEmail(t.Context(), "127.0.0.1", "1", "", "", "", "a@example.com\r\nRCPT TO:<b@example.com>", "l", "de")
	require.Error(t, err)
}

// TestStartPasswordReset_HangingSMTPFreesSlotAndLookupPoolIsReleased: with a
// stuck mail server the delivery slot must come back after the timeout, and
// while the send is in progress the lookup slot must already be free (the
// lookup pool must not reflect account existence).
func TestStartPasswordReset_HangingSMTPFreesSlotAndLookupPoolIsReleased(t *testing.T) {
	pool := resetTestDB(t)
	ctx := t.Context()
	email := fmt.Sprintf("reset-hang-%d@example.com", time.Now().UnixNano())
	var userID string
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO users (email, display_name, role, is_active)
		VALUES ($1, 'Reset Hang', 'viewer', TRUE)
		RETURNING id::text`, email).Scan(&userID))
	t.Cleanup(func() {
		_, _ = pool.Exec(context.WithoutCancel(ctx), `DELETE FROM password_reset_tokens WHERE user_id = $1::uuid`, userID)
		_, _ = pool.Exec(context.WithoutCancel(ctx), `DELETE FROM users WHERE id = $1::uuid`, userID)
	})

	host, port := hangingSMTP(t)
	svc := NewService(pool, nil, mustInternalKey(t))
	svc.resetTimeout = 500 * time.Millisecond

	svc.StartPasswordReset(ctx, PasswordResetRequest{Email: email, FrontendURL: "https://x", SMTPHost: host, SMTPPort: port})

	require.Eventually(t, func() bool { return len(svc.resetSends) == 1 }, 2*time.Second, 5*time.Millisecond,
		"delivery never took a send slot")
	assert.Empty(t, svc.resetLookups, "lookup slot must be released before the SMTP delivery starts")
	require.Eventually(t, func() bool { return len(svc.resetSends) == 0 }, 3*time.Second, 10*time.Millisecond,
		"send slot still held after the timeout — a hanging SMTP server would exhaust the pool")
}

// TestPasswordResetRequest_CredentialLimiterStillApplies proves the IP rate
// limiter passed into Register still guards the reset route after the change.
func TestPasswordResetRequest_CredentialLimiterStillApplies(t *testing.T) {
	var hits int
	limiter := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			hits++
			return c.NoContent(http.StatusTooManyRequests)
		}
	}
	e := echo.New()
	Register(e.Group("/auth"), &Handler{}, limiter, SSOLimiters{})

	code, _, _ := postResetRequest(t, e, "someone@example.com")
	assert.Equal(t, http.StatusTooManyRequests, code)
	assert.Equal(t, 1, hits, "credential limiter must run for /password-reset/request")
}
