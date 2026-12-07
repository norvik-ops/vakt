package admin

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// testHostKey returns a fresh ed25519 public key as "ssh-ed25519 <base64>".
func testHostKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	return sshPub.Type() + " " + base64.StdEncoding.EncodeToString(sshPub.Marshal())
}

// Das SFTP-Ziel muss den Host-Schlüssel des Servers kennen, sonst prüft rclone
// ihn nicht und ein Man-in-the-Middle bekommt das SFTP-Passwort. Angenommen
// werden die beiden Formen, die Admins tatsächlich in der Hand haben: die
// Zeile aus ssh-keyscan und der nackte öffentliche Schlüssel.
func TestNormalizeSFTPHostKey(t *testing.T) {
	key := testHostKey(t)

	cases := []struct {
		name string
		in   string
	}{
		{"nackter Schlüssel", key},
		{"ssh-keyscan-Zeile", "backup.example.com " + key},
		{"ssh-keyscan-Zeile mit Port", "[backup.example.com]:2222 " + key},
		{"mit Kommentar und Leerraum", "  " + key + " root@backup\n"},
		{"keyscan-Kommentarzeile davor", "# backup.example.com:22 SSH-2.0-OpenSSH_9.6\nbackup.example.com " + key + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeSFTPHostKey(tc.in)
			require.NoError(t, err)
			assert.Equal(t, key, got)
		})
	}

	bad := []struct {
		name    string
		in      string
		wantErr error
	}{
		{"leer", "   ", errSFTPHostKeyMissing},
		{"SHA256-Fingerprint", "SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU", errSFTPHostKeyFingerprint},
		{"Unsinn", "kein schlüssel", errSFTPHostKeyInvalid},
		{"kaputtes Base64", "ssh-ed25519 AAAA!!!", errSFTPHostKeyInvalid},
		{"zwei Schlüssel", key + "\n" + testHostKey(t), errSFTPHostKeyMultiple},
	}
	for _, tc := range bad {
		t.Run("abgelehnt: "+tc.name, func(t *testing.T) {
			_, err := normalizeSFTPHostKey(tc.in)
			require.ErrorIs(t, err, tc.wantErr)
		})
	}
}

// Speichern eines SFTP-Ziels ohne (gültigen) Host-Schlüssel wird mit 400
// abgelehnt — bevor irgendetwas die Datenbank berührt. Ohne diese Prüfung
// landete ein Ziel ohne Schlüssel in der Konfiguration und der Upload lief
// ungeprüft.
func TestUpdateOrgBackupDest_sftpRequiresHostKey(t *testing.T) {
	h := NewHandler(NewService(nil, ""))

	cases := []struct {
		name     string
		hostKey  string
		wantCode string
	}{
		{"fehlt", "", "ADMIN_BACKUP_DEST_HOST_KEY_REQUIRED"},
		{"Fingerprint", "SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU", "ADMIN_BACKUP_DEST_HOST_KEY_FINGERPRINT"},
		{"ungültig", "ssh-ed25519 kaputt", "ADMIN_BACKUP_DEST_HOST_KEY_INVALID"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{
				"type": "sftp", "host": "backup.example.com", "port": 22,
				"user": "u", "pass": "p", "remote_path": "/vakt", "host_key": tc.hostKey,
			})
			req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/org/backup-dest", strings.NewReader(string(body)))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			c := echo.New().NewContext(req, rec)
			c.Set("org_id", "00000000-0000-0000-0000-000000000001")

			require.NoError(t, h.UpdateOrgBackupDest(c))
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			var resp map[string]string
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			assert.Equal(t, tc.wantCode, resp["code"])
		})
	}
}
