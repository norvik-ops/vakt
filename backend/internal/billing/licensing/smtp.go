// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package licensing

import (
	"crypto/tls"
	"errors"
	"net"
	"net/smtp"
	"strings"
	"time"
)

// smtpTimeout begrenzt einen Mailversand insgesamt: Verbindungsaufbau UND jede Antwort
// des Servers. smtp.SendMail kennt kein Zeitlimit — ein hängender Mailserver hielt eine
// Freigabe beliebig lange fest, nachdem die Rechnung schon in Lexware stand. Lief das
// über die zehn Minuten, nach denen das Panel eine Freigabe als „unklar" anbietet,
// konnte ein Mensch sie zurücksetzen, während der alte Lauf noch weiterschrieb.
var smtpTimeout = 30 * time.Second

// SendMail tut, was smtp.SendMail tut (STARTTLS, wenn angeboten; AUTH, wenn gesetzt),
// aber mit smtpTimeout für Verbindung und Gespräch.
func SendMail(addr string, a smtp.Auth, from string, to []string, msg []byte) error {
	for _, s := range append([]string{from}, to...) {
		if strings.ContainsAny(s, "\r\n") {
			return errors.New("smtp: Adresse enthält einen Zeilenumbruch")
		}
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	conn, err := (&net.Dialer{Timeout: smtpTimeout}).Dial("tcp", addr)
	if err != nil {
		return err
	}
	if err := conn.SetDeadline(time.Now().Add(smtpTimeout)); err != nil {
		_ = conn.Close()
		return err
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer func() { _ = c.Close() }()
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if a != nil {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("smtp: Server bietet keine Anmeldung (AUTH) an")
		}
		if err := c.Auth(a); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range to {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}
