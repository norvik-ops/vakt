package auth

import (
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// UseMinBcryptCostForTests lowers the bcrypt cost of backup codes, recovery
// codes and the dummy hash to bcrypt.MinCost, as this package's own TestMain
// does (recovery_codes_test.go). Other packages that drive /auth/2fa/confirm,
// /recovery or backup codes through the real handlers need it too: one cost-12
// hash takes ~2.4s under -race, confirm alone makes ten, and internal/admin ran
// into the 2-minute CI timeout (PR #370).
//
// Call it from TestMain only. Outside a test binary it panics instead of
// weakening production hashes.
func UseMinBcryptCostForTests() {
	if !testing.Testing() {
		panic("auth.UseMinBcryptCostForTests called outside a test binary")
	}
	recoveryCodeBcryptCost = bcrypt.MinCost
	backupCodeBcryptCost = bcrypt.MinCost
	dummyBcryptCost = bcrypt.MinCost
}
