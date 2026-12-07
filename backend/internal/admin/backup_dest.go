package admin

import (
	"encoding/base64"
	"errors"
	"strings"

	"golang.org/x/crypto/ssh"
)

// SFTP host key pinning for the guided off-site backup destination.
//
// Without a pinned host key rclone connects to any server that answers on the
// configured host ("No host key validation is being performed") — a
// man-in-the-middle receives the SFTP password. The host key is therefore
// mandatory for type "sftp": the settings form refuses to save without it, and
// backup-cron.sh refuses to upload without it (no fallback to unchecked).
//
// We store the public key itself ("<type> <base64>"), not a SHA256 fingerprint:
// rclone only verifies against a known_hosts file, and a known_hosts line needs
// the full key. backup-cron.sh writes that line with the configured host/port.

var (
	errSFTPHostKeyMissing     = errors.New("sftp host key missing")
	errSFTPHostKeyFingerprint = errors.New("sftp host key is a fingerprint, the public key is required")
	errSFTPHostKeyInvalid     = errors.New("sftp host key is not a valid SSH public key")
	errSFTPHostKeyMultiple    = errors.New("sftp host key must be exactly one key")
)

// normalizeSFTPHostKey accepts either a bare public key ("ssh-ed25519 AAAA…",
// optionally with a comment) or a known_hosts / ssh-keyscan line
// ("host ssh-ed25519 AAAA…"). Empty lines and "#" comment lines (ssh-keyscan
// prints one per host) are ignored. Exactly one key must remain. The result is
// the canonical "<type> <base64>" form without host and comment.
func normalizeSFTPHostKey(raw string) (string, error) {
	var keyLines []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		keyLines = append(keyLines, line)
	}
	switch {
	case len(keyLines) == 0:
		return "", errSFTPHostKeyMissing
	case len(keyLines) > 1:
		return "", errSFTPHostKeyMultiple
	}
	line := keyLines[0]
	if strings.HasPrefix(strings.ToUpper(line), "SHA256:") || strings.HasPrefix(strings.ToUpper(line), "MD5:") {
		return "", errSFTPHostKeyFingerprint
	}

	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		// Not a bare key — try a known_hosts line (host pattern in front).
		marker, _, kpub, _, _, khErr := ssh.ParseKnownHosts([]byte(line))
		if khErr != nil || marker != "" {
			return "", errSFTPHostKeyInvalid
		}
		pub = kpub
	}
	return pub.Type() + " " + base64.StdEncoding.EncodeToString(pub.Marshal()), nil
}

// sftpHostKeyErrorCode maps a normalizeSFTPHostKey error to the API error code
// the settings form translates into a hint.
func sftpHostKeyErrorCode(err error) string {
	switch {
	case errors.Is(err, errSFTPHostKeyMissing):
		return "ADMIN_BACKUP_DEST_HOST_KEY_REQUIRED"
	case errors.Is(err, errSFTPHostKeyFingerprint):
		return "ADMIN_BACKUP_DEST_HOST_KEY_FINGERPRINT"
	default:
		return "ADMIN_BACKUP_DEST_HOST_KEY_INVALID"
	}
}
