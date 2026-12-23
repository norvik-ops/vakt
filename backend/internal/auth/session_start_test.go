// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The session start (Claims.AuthTime) decides whether a TOTP counts for a
// re-authentication: only a TOTP set up before it does. It must survive the
// token round trip, and a refresh must not move it — otherwise every hourly
// refresh would turn a TOTP enrolled inside the session into an "older" one.

func TestClaimsAuthTime_roundTrip(t *testing.T) {
	key := mustInternalKey(t)
	at := time.Now().Add(-3 * time.Hour)

	tok, err := IssueAccessToken(key, Claims{UserID: "u", OrgID: "o", Roles: []string{"Admin"}, AuthTime: at})
	require.NoError(t, err)
	c, err := ParseAccessToken(key, tok)
	require.NoError(t, err)
	assert.Equal(t, at.UnixMilli(), c.AuthTime.UnixMilli())

	// A token without the claim (minted before it existed) reads as unknown.
	old, err := IssueAccessToken(key, Claims{UserID: "u", OrgID: "o", Roles: []string{"Admin"}})
	require.NoError(t, err)
	c, err = ParseAccessToken(key, old)
	require.NoError(t, err)
	assert.True(t, c.AuthTime.IsZero())
}

func TestRefresh_keepsTheSessionStart(t *testing.T) {
	pool := samlTakeoverDB(t)
	url := os.Getenv("VAKT_REDIS_URL")
	if url == "" {
		t.Skip("VAKT_REDIS_URL not set — der Refresh-Test braucht eine echte Redis (in CI gesetzt)")
	}
	opt, err := redis.ParseURL(url)
	require.NoError(t, err)
	rdb := redis.NewClient(opt)
	t.Cleanup(func() { _ = rdb.Close() })
	ctx := context.Background()
	require.NoError(t, rdb.Ping(ctx).Err())

	tag := samlTakeoverTag()
	orgID := seedSAMLOrg(t, pool, "authtime-"+tag)
	userID := seedSSOAccount(t, pool, orgID, "authtime-"+tag+"@example.com", "", "", true, true)
	svc := NewService(pool, rdb, mustInternalKey(t))

	signedIn := time.Now().Add(-2 * time.Hour)
	first, err := svc.issueTokenPair(ctx, userID, orgID, []string{"Admin"}, "ua", false, signedIn)
	require.NoError(t, err)

	second, err := svc.Refresh(ctx, first.RefreshToken)
	require.NoError(t, err)
	third, err := svc.Refresh(ctx, second.RefreshToken)
	require.NoError(t, err)
	for _, tok := range []string{second.AccessToken, third.AccessToken} {
		c, err := ParseAccessToken(svc.key, tok)
		require.NoError(t, err)
		assert.Equal(t, signedIn.UnixMilli(), c.AuthTime.UnixMilli(), "Refresh ist keine Anmeldung")
	}

	// A real sign-in starts the session now.
	fresh, err := svc.issueTokenPair(ctx, userID, orgID, []string{"Admin"}, "ua", false, time.Now())
	require.NoError(t, err)
	c, err := ParseAccessToken(svc.key, fresh.AccessToken)
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), c.AuthTime, time.Minute)
}
