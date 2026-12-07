// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/matharnica/vakt/internal/shared/demo"
)

// prepareDemoMode runs once at start when VAKT_DEMO=true.
//
// It does NOT seed anything. Older releases created a shared, permanent demo
// org here whose sign-in details were fixed and stood in the public source —
// on a public instance a ready-made admin login for everyone. Visitors get
// their own ephemeral org through POST /api/v1/demo/login instead.
//
// What it does: lock the sign-in of that shared org, in case the database was
// carried over from an older release. Fail closed — if the lock does not hold,
// the caller refuses to start.
func prepareDemoMode(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := demo.LockLegacySharedOrg(ctx, pool)
	return err
}
