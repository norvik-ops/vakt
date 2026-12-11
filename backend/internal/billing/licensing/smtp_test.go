// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package licensing

import (
	"net"
	"testing"
	"time"
)

// TestSendMailTimesOut: Ein Mailserver, der die Verbindung annimmt und nie antwortet,
// hält den Versand höchstens smtpTimeout fest — smtp.SendMail wartete ewig.
func TestSendMailTimesOut(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }() // schweigt, bis der Test endet
		}
	}()
	old := smtpTimeout
	smtpTimeout = 300 * time.Millisecond
	t.Cleanup(func() { smtpTimeout = old })

	start := time.Now()
	err = SendMail(ln.Addr().String(), nil, "a@example.invalid", []string{"b@example.invalid"}, []byte("x"))
	if err == nil {
		t.Fatal("kein Fehler gegen einen schweigenden Server")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Versand hing %v, erwartet etwa %v", d, smtpTimeout)
	}
	if err := SendMail("x:25", nil, "a@example.invalid\r\nRCPT TO:<c@x>", []string{"b@x"}, nil); err == nil {
		t.Error("Zeilenumbruch in der Absenderadresse nicht abgelehnt")
	}
}
