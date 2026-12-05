// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import "context"

// GetSoAEntries returns all controls for the org's frameworks with SoA metadata.
func (s *Service) GetSoAEntries(ctx context.Context, orgID string) ([]SoAEntry, error) {
	return s.repo.GetSoAEntries(ctx, orgID)
}
