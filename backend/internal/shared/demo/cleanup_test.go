// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package demo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// The UI promises „wird nach 4 Stunden gelöscht" — the lifetime defaults to 4 h
// and can be shortened, never extended past that promise.
func TestSessionLifetimeFromHours(t *testing.T) {
	assert.Equal(t, 4*time.Hour, SessionLifetimeFromHours(0), "unset → default 4 h")
	assert.Equal(t, 4*time.Hour, SessionLifetimeFromHours(-3))
	assert.Equal(t, 2*time.Hour, SessionLifetimeFromHours(2))
	assert.Equal(t, 4*time.Hour, SessionLifetimeFromHours(4))
	assert.Equal(t, 4*time.Hour, SessionLifetimeFromHours(24), "above the promise is capped")
}

func TestEphemeralSlugPatternIsTight(t *testing.T) {
	assert.Regexp(t, ephemeralSlugPattern, "demo-a3f2b1c9")
	for _, s := range []string{"demo", "demo-gmbh", "demo-a3f2b1c9x", "xdemo-a3f2b1c9", "demo-A3F2B1C9"} {
		assert.NotRegexp(t, ephemeralSlugPattern, s)
	}
}
