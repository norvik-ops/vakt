// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// Der Freigabe-Link aus der Verkäufer-Mail: GET zeigt nur eine Bestätigungsseite, erst
// der POST mit dem Token im Formular-Body gibt frei. Linkscanner im Postfach rufen GET
// auf — vorher löste schon das eine finalisierte Rechnung und einen Schlüssel aus.
//
// Gegen echtes Postgres, als Freilizenz (kein Lexware nötig, derselbe Freigabeweg).

func approveCall(t *testing.T, h *Handler, method, id, queryToken, bodyToken string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v1/billing/quote-request/" + id + "/approve"
	if queryToken != "" {
		target += "?token=" + url.QueryEscape(queryToken)
	}
	var req *http.Request
	if method == http.MethodPost {
		form := url.Values{}
		if bodyToken != "" {
			form.Set("token", bodyToken)
		}
		req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationForm)
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)
	c.SetParamNames("id")
	c.SetParamValues(id)
	var err error
	if method == http.MethodPost {
		err = h.ApproveConfirm(c)
	} else {
		err = h.Approve(c)
	}
	require.NoError(t, err)
	return rec
}

func TestApproveDB_GetConfirmsOnlyPostApproves(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	tag := linkTag(t)
	token := "zzz-approve-token-" + tag
	sum := sha256.Sum256([]byte(token))

	var id string
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, country_code, product, interval, is_free)
		VALUES ('ZZZ Approve GmbH', $1, $2, 'DE', 'pro', 'year', true) RETURNING id::text`,
		"zzz-approve-"+tag+"@example.invalid", hex.EncodeToString(sum[:])).Scan(&id))
	t.Cleanup(func() {
		c := context.Background()
		_, _ = db.Exec(c, `DELETE FROM billing_invoices WHERE subscription_id = $1::uuid`, id)
		_, _ = db.Exec(c, `DELETE FROM billing_licenses WHERE subscription_id = $1::uuid`, id)
		_, _ = db.Exec(c, `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, id)
	})

	sink := newSMTPSink(t)
	h := renewalHandler(t, db, sink)

	state := func() (string, int) {
		t.Helper()
		var st string
		var licences int
		require.NoError(t, db.QueryRow(ctx, `
			SELECT status, (SELECT count(*) FROM billing_licenses WHERE subscription_id = $1::uuid)
			  FROM billing_quote_requests WHERE id = $1::uuid`, id).Scan(&st, &licences))
		return st, licences
	}

	// GET, zweimal (Scanner, dann Mensch; oder Neuladen): nur die Bestätigungsseite.
	for i := 0; i < 2; i++ {
		rec := approveCall(t, h, http.MethodGet, id, token, "")
		require.Equal(t, http.StatusOK, rec.Code)
		body := rec.Body.String()
		require.Contains(t, body, "Bestellung freigeben?")
		require.Contains(t, body, `<form method="post">`)
		require.Contains(t, body, "ZZZ Approve GmbH")
		require.Contains(t, rec.Header().Get("Content-Security-Policy"), "form-action 'self'")
		st, licences := state()
		require.Equal(t, "requested", st, "GET darf den Status nicht ändern")
		require.Zero(t, licences, "GET darf keine Lizenz ausstellen")
	}
	require.Zero(t, sink.count(), "GET darf keine Mail auslösen")

	// GET mit falschem Token: Link ungültig, keine Bestätigungsseite.
	rec := approveCall(t, h, http.MethodGet, id, "falsch", "")
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.NotContains(t, rec.Body.String(), "<form")

	// POST mit dem Token nur in der URL: abgelehnt.
	rec = approveCall(t, h, http.MethodPost, id, token, "")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	st, licences := state()
	require.Equal(t, "requested", st)
	require.Zero(t, licences)

	// POST mit falschem Token im Body: abgelehnt.
	rec = approveCall(t, h, http.MethodPost, id, "", "falsch")
	require.Equal(t, http.StatusForbidden, rec.Code)
	st, _ = state()
	require.Equal(t, "requested", st)

	// POST mit Token im Body: Freigabe.
	rec = approveCall(t, h, http.MethodPost, id, token, token)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "Freilizenz ausgestellt")
	st, licences = state()
	require.Equal(t, "paid", st)
	require.Equal(t, 1, licences)

	// Zweiter POST: nichts erneut erstellt.
	rec = approveCall(t, h, http.MethodPost, id, token, token)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "Bereits freigegeben")
	_, licences = state()
	require.Equal(t, 1, licences, "der zweite POST hat eine weitere Lizenz ausgestellt")

	// GET nach der Freigabe: kein Formular mehr.
	rec = approveCall(t, h, http.MethodGet, id, token, "")
	require.Contains(t, rec.Body.String(), "Bereits freigegeben")
	require.NotContains(t, rec.Body.String(), "<form")
}
