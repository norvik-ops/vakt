// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package vaktcomply

import (
	"errors"
	"testing"

	"github.com/matharnica/vakt/internal/modules/vaktcomply/policy"
)

// guardStatusFields entscheidet für Nicht-Admins bei approval_required, was
// geschrieben wird. Datenbanknaher Gegenbeweis (Nicht-Admin 403, Admin 200,
// Sammeländerung, verdeckte Felder, Zustand in der DB):
// integration_test/control_status_approval_real_test.go.
func TestGuardStatusFields(t *testing.T) {
	type f = policy.ControlStatusFields
	tests := []struct {
		name      string
		current   f
		requested f
		wantErr   bool
	}{
		{"auf nicht anwendbar setzen", f{}, f{NotApplicable: true, Reason: "x"}, true},
		{"nicht anwendbar aufheben", f{NotApplicable: true}, f{}, true},
		{"manual_status setzen", f{}, f{ManualStatus: "implemented"}, true},
		{"manual_status zurücksetzen", f{ManualStatus: "in_progress"}, f{}, true},
		{"NA-Begründung ändern", f{NotApplicable: true, Reason: "alt"}, f{NotApplicable: true, Reason: "neu"}, true},
		{"unverändert", f{ManualStatus: "in_progress"}, f{ManualStatus: "in_progress"}, false},
		// Security-Review PR #254: verdeckte Felder dürfen nicht durchrutschen.
		{"NA gleich, verdeckter manual_status anders", f{NotApplicable: true, Reason: "r", ManualStatus: "in_progress"}, f{NotApplicable: true, Reason: "r", ManualStatus: "implemented"}, false},
		{"anwendbar gleich, verdeckte Begründung anders", f{Reason: "alt", ManualStatus: "implemented"}, f{Reason: "neu", ManualStatus: "implemented"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := guardStatusFields(tc.current, tc.requested)
			if tc.wantErr {
				if !errors.Is(err, ErrControlStatusNeedsApproval) {
					t.Fatalf("err = %v, want ErrControlStatusNeedsApproval", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			// Erlaubt heißt: alle drei Statusfelder bleiben exakt beim aktuellen
			// Stand — auch die verdeckten.
			if got != tc.current {
				t.Fatalf("geschrieben würde %+v, erwartet unverändert %+v", got, tc.current)
			}
		})
	}
}

// Review PR #254 („Sollte 1"): Nicht gesendete Statusfelder bleiben beim
// aktuellen Stand — auch bei Werten, die die Oberfläche nicht kennt
// ('not_implemented', 'partial'). Erst über den gemergten Stand entscheidet
// guardStatusFields; ein einzelnes gesendetes Statusfeld bleibt eine Änderung.
func TestUpdateControlInputStatusFieldsWithGuard(t *testing.T) {
	type f = policy.ControlStatusFields
	str := func(s string) *string { return &s }
	yes := true
	score := 2
	tests := []struct {
		name    string
		current f
		input   policy.UpdateControlInput
		want    f
		wantErr bool
	}{
		{"nur Verantwortlicher bei not_implemented", f{ManualStatus: "not_implemented"}, policy.UpdateControlInput{Owner: "Erika"}, f{ManualStatus: "not_implemented"}, false},
		{"nur Reifegrad bei partial", f{ManualStatus: "partial"}, policy.UpdateControlInput{MaturityScore: &score}, f{ManualStatus: "partial"}, false},
		{"nur Reifegrad bei NA", f{NotApplicable: true, Reason: "r"}, policy.UpdateControlInput{MaturityScore: &score}, f{NotApplicable: true, Reason: "r"}, false},
		{"manual_status leer gesendet", f{ManualStatus: "not_implemented"}, policy.UpdateControlInput{ManualStatus: str("")}, f{}, true},
		{"nur not_applicable gesendet", f{ManualStatus: "partial"}, policy.UpdateControlInput{NotApplicable: &yes}, f{NotApplicable: true, ManualStatus: "partial"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requested := tc.input.StatusFields(tc.current)
			if requested != tc.want {
				t.Fatalf("gemergt %+v, erwartet %+v", requested, tc.want)
			}
			_, err := guardStatusFields(tc.current, requested)
			if tc.wantErr != errors.Is(err, ErrControlStatusNeedsApproval) {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
