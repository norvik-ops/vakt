package admin

import (
	"testing"

	"github.com/matharnica/vakt/internal/auth"
)

// TestMain lowers the bcrypt cost for the whole package: the OIDC tests drive
// /auth/2fa/confirm, /recovery and backup codes through the real handlers, and
// at cost 12 under -race those three tests alone took ~130s — past the 2-minute
// CI timeout. The assertions do not depend on the cost.
func TestMain(m *testing.M) {
	auth.UseMinBcryptCostForTests()
	m.Run()
}
