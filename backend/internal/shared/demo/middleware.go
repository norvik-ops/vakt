// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package demo

import (
	"net/http"

	"github.com/labstack/echo/v4"
)

// RestrictedMessage is the answer a demo visitor gets for a write the public
// demo does not allow.
const RestrictedMessage = "Diese Funktion ist in der öffentlichen Demo nicht verfügbar."

// AllowedWrites lists every write route (POST, PUT, PATCH, DELETE) a demo
// visitor may call. Keys are "METHOD <echo route template>", exactly as
// e.Routes() reports them.
//
// Why an allowlist and not a block list: the block list it replaced (until
// 2026-12) still named routes that no longer existed and missed the ones that
// matter for a public instance — the org-wide AI address (SSRF into the Docker
// network), SMTP, backup targets, integrations, webhooks, API keys, SCIM and
// the licence. Every route added later was open by default. Here a new write
// route is closed in demo mode until someone adds it on purpose.
//
// Deliberately NOT allowed (all write routes outside this list), by reason:
//   - outgoing connections chosen by the visitor (SSRF / abuse as a proxy):
//     /admin/org/* (AI, SMTP, LDAP, SIEM, SAML metadata, backup target),
//     /integrations/*, /webhooks, /alerting/*, /admin/notifications/*,
//     /vaktcomply/ccm/* (HTTP endpoint checks), /vaktcomply/controls/:id/collect;
//   - e-mail to addresses the visitor types: invitations, password reset,
//     scheduled reports, policy acceptance campaigns, supplier assessments;
//   - access that outlives or bypasses the demo session: API keys, SCIM tokens,
//     auditor invites and links, trust center publishing, SSO callbacks,
//     registration, 2FA changes, account deletion;
//   - instance-wide state: /setup, /license/activate, /system/update,
//     /retention/config, /settings/*, /admin/*;
//   - uploads stored where the demo cleanup does not reach
//     (/vaktcomply/resilience-tests/:id/attachment).
//
// TestAllowedWritesMatchRealRoutes (cmd/api, integration) checks this list
// against the routes the server really registers.
var AllowedWrites = map[string]struct{}{
	// Sign-in and session handling.
	"POST /api/v1/auth/login":          {},
	"POST /api/v1/auth/logout":         {},
	"POST /api/v1/auth/refresh":        {},
	"DELETE /api/v1/auth/sessions":     {},
	"DELETE /api/v1/auth/sessions/:id": {},
	"POST /api/v1/demo/login":          {},
	"POST /api/v1/demo/start":          {},

	// Personal and UI state.
	"POST /api/v1/comments":                         {},
	"DELETE /api/v1/comments/:id":                   {},
	"POST /api/v1/dashboard/notifications/:id/read": {},
	"POST /api/v1/dashboard/notifications/read-all": {},
	"POST /api/v1/errors":                           {},
	"POST /api/v1/feedback":                         {},
	"PUT /api/v1/notifications/preferences":         {},
	"POST /api/v1/onboarding/dismiss":               {},
	"POST /api/v1/public/nis2-assessment/answer":    {},
	"POST /api/v1/public/nis2-assessment/start":     {},

	// Vakt Comply — the ISMS itself, scoped to the visitor's own demo org.
	"POST /api/v1/vaktcomply/access-reviews":                                {},
	"DELETE /api/v1/vaktcomply/access-reviews/:id":                          {},
	"PUT /api/v1/vaktcomply/access-reviews/:id":                             {},
	"POST /api/v1/vaktcomply/access-reviews/:id/items":                      {},
	"PUT /api/v1/vaktcomply/access-reviews/:id/items/:itemId":               {},
	"POST /api/v1/vaktcomply/ai-systems":                                    {},
	"DELETE /api/v1/vaktcomply/ai-systems/:id":                              {},
	"PATCH /api/v1/vaktcomply/ai-systems/:id":                               {},
	"POST /api/v1/vaktcomply/ai-systems/:id/classify":                       {},
	"POST /api/v1/vaktcomply/ai-systems/:id/documentation":                  {},
	"POST /api/v1/vaktcomply/ai/advice":                                     {},
	"POST /api/v1/vaktcomply/ai/agent/run":                                  {},
	"POST /api/v1/vaktcomply/ai/agent/runs/:run_id/approve":                 {},
	"POST /api/v1/vaktcomply/ai/agent/runs/:run_id/reject":                  {},
	"POST /api/v1/vaktcomply/ai/chat/stream":                                {},
	"POST /api/v1/vaktcomply/ai/controls/:id/explain":                       {},
	"POST /api/v1/vaktcomply/ai/draft-policy":                               {},
	"POST /api/v1/vaktcomply/ai/incident-guide":                             {},
	"DELETE /api/v1/vaktcomply/ai/insights/:id":                             {},
	"POST /api/v1/vaktcomply/ai/report":                                     {},
	"POST /api/v1/vaktcomply/ai/risks/:id/narrative":                        {},
	"POST /api/v1/vaktcomply/approvals/:id/approve":                         {},
	"POST /api/v1/vaktcomply/approvals/:id/reject":                          {},
	"PATCH /api/v1/vaktcomply/assessments/:id":                              {},
	"PATCH /api/v1/vaktcomply/assessments/:id/answers/:aid":                 {},
	"POST /api/v1/vaktcomply/assets":                                        {},
	"DELETE /api/v1/vaktcomply/assets/:id":                                  {},
	"PUT /api/v1/vaktcomply/assets/:id":                                     {},
	"POST /api/v1/vaktcomply/assets/import":                                 {},
	"POST /api/v1/vaktcomply/assets/import/csv":                             {},
	"POST /api/v1/vaktcomply/audit-plans":                                   {},
	"PUT /api/v1/vaktcomply/audit-plans/:id":                                {},
	"POST /api/v1/vaktcomply/audit-program":                                 {},
	"PUT /api/v1/vaktcomply/audit-program/:id":                              {},
	"PATCH /api/v1/vaktcomply/audit-program/:id/complete":                   {},
	"POST /api/v1/vaktcomply/audit-program/:id/findings":                    {},
	"POST /api/v1/vaktcomply/audits":                                        {},
	"PATCH /api/v1/vaktcomply/audits/:id":                                   {},
	"POST /api/v1/vaktcomply/audits/:id/capas":                              {},
	"POST /api/v1/vaktcomply/audits/:id/collab-tasks":                       {},
	"POST /api/v1/vaktcomply/audits/:id/comments":                           {},
	"POST /api/v1/vaktcomply/authority-contacts":                            {},
	"POST /api/v1/vaktcomply/backup/jobs":                                   {},
	"DELETE /api/v1/vaktcomply/backup/jobs/:id":                             {},
	"PUT /api/v1/vaktcomply/backup/jobs/:id":                                {},
	"POST /api/v1/vaktcomply/backup/jobs/:id/restore-tests":                 {},
	"POST /api/v1/vaktcomply/bcm/emergency-contacts":                        {},
	"DELETE /api/v1/vaktcomply/bcm/emergency-contacts/:id":                  {},
	"PUT /api/v1/vaktcomply/bcm/emergency-contacts/:id":                     {},
	"POST /api/v1/vaktcomply/bcm/recovery-plans":                            {},
	"DELETE /api/v1/vaktcomply/bcm/recovery-plans/:id":                      {},
	"PUT /api/v1/vaktcomply/bcm/recovery-plans/:id":                         {},
	"POST /api/v1/vaktcomply/bcp/plans":                                     {},
	"DELETE /api/v1/vaktcomply/bcp/plans/:id":                               {},
	"PATCH /api/v1/vaktcomply/bcp/plans/:id":                                {},
	"POST /api/v1/vaktcomply/bcp/plans/:id/evidence":                        {},
	"POST /api/v1/vaktcomply/bcp/plans/:id/tests":                           {},
	"POST /api/v1/vaktcomply/bia/processes":                                 {},
	"DELETE /api/v1/vaktcomply/bia/processes/:id":                           {},
	"PUT /api/v1/vaktcomply/bia/processes/:id":                              {},
	"POST /api/v1/vaktcomply/bsi-modeling":                                  {},
	"DELETE /api/v1/vaktcomply/bsi-modeling/:id":                            {},
	"PATCH /api/v1/vaktcomply/bsi-modeling/:id":                             {},
	"POST /api/v1/vaktcomply/bsi/target-objects":                            {},
	"DELETE /api/v1/vaktcomply/bsi/target-objects/:id":                      {},
	"PUT /api/v1/vaktcomply/bsi/target-objects/:id":                         {},
	"PUT /api/v1/vaktcomply/bsi/target-objects/:id/check/:anforderungId":    {},
	"POST /api/v1/vaktcomply/bsi/target-objects/:id/check/bulk":             {},
	"POST /api/v1/vaktcomply/bsi/target-objects/:id/dependencies":           {},
	"DELETE /api/v1/vaktcomply/bsi/target-objects/:id/dependencies/:depId":  {},
	"POST /api/v1/vaktcomply/bsi/target-objects/:id/modeling":               {},
	"DELETE /api/v1/vaktcomply/bsi/target-objects/:id/modeling/:bausteinId": {},
	"PUT /api/v1/vaktcomply/bsi/target-objects/:id/protection-override":     {},
	"POST /api/v1/vaktcomply/bsi/target-objects/:id/risks":                  {},
	"DELETE /api/v1/vaktcomply/bsi/target-objects/:id/risks/:riskId":        {},
	"PUT /api/v1/vaktcomply/bsi/target-objects/:id/risks/:riskId":           {},
	"POST /api/v1/vaktcomply/capas":                                         {},
	"DELETE /api/v1/vaktcomply/capas/:id":                                   {},
	"PATCH /api/v1/vaktcomply/capas/:id":                                    {},
	"POST /api/v1/vaktcomply/capas/:id/effectiveness-check":                 {},
	"PATCH /api/v1/vaktcomply/capas/:id/nc-fields":                          {},
	"PATCH /api/v1/vaktcomply/capas/bulk":                                   {},
	"DELETE /api/v1/vaktcomply/collab-tasks/:tid":                           {},
	"PATCH /api/v1/vaktcomply/collab-tasks/:tid":                            {},
	"DELETE /api/v1/vaktcomply/comments/:cid":                               {},
	"POST /api/v1/vaktcomply/controls/:controlId/exceptions":                {},
	"PATCH /api/v1/vaktcomply/controls/:id":                                 {},
	"POST /api/v1/vaktcomply/controls/:id/approval-request":                 {},
	"POST /api/v1/vaktcomply/controls/:id/collab-tasks":                     {},
	"POST /api/v1/vaktcomply/controls/:id/comments":                         {},
	"POST /api/v1/vaktcomply/controls/:id/evidence":                         {},
	"POST /api/v1/vaktcomply/controls/:id/evidence-files":                   {},
	"POST /api/v1/vaktcomply/controls/:id/evidence/upload":                  {},
	"POST /api/v1/vaktcomply/controls/:id/measures":                         {},
	"DELETE /api/v1/vaktcomply/controls/:id/measures/:mid":                  {},
	"PATCH /api/v1/vaktcomply/controls/:id/measures/:mid":                   {},
	"POST /api/v1/vaktcomply/controls/:id/review":                           {},
	"PATCH /api/v1/vaktcomply/controls/:id/soa":                             {},
	"PATCH /api/v1/vaktcomply/controls/bulk":                                {},
	"POST /api/v1/vaktcomply/crypto-keys":                                   {},
	"DELETE /api/v1/vaktcomply/crypto-keys/:id":                             {},
	"POST /api/v1/vaktcomply/crypto-keys/:id/rotate":                        {},
	"POST /api/v1/vaktcomply/dora/third-parties":                            {},
	"DELETE /api/v1/vaktcomply/dora/third-parties/:id":                      {},
	"PATCH /api/v1/vaktcomply/dora/third-parties/:id":                       {},
	"POST /api/v1/vaktcomply/dora/third-parties/:id/controls":               {},
	"DELETE /api/v1/vaktcomply/dora/third-parties/:id/controls/:controlId":  {},
	"DELETE /api/v1/vaktcomply/evidence-files/:fid":                         {},
	"POST /api/v1/vaktcomply/evidence/:id/review":                           {},
	"POST /api/v1/vaktcomply/evidence/auto/:id/assign":                      {},
	"DELETE /api/v1/vaktcomply/exceptions/:id":                              {},
	"PUT /api/v1/vaktcomply/exceptions/:id":                                 {},
	"DELETE /api/v1/vaktcomply/framework-mappings/:id":                      {},
	"DELETE /api/v1/vaktcomply/frameworks/:id":                              {},
	"POST /api/v1/vaktcomply/frameworks/:name/enable":                       {},
	"POST /api/v1/vaktcomply/frameworks/BSI/enable":                         {},
	"POST /api/v1/vaktcomply/frameworks/CRA/enable":                         {},
	"POST /api/v1/vaktcomply/frameworks/DORA/enable":                        {},
	"POST /api/v1/vaktcomply/frameworks/EUAIACT/enable":                     {},
	"POST /api/v1/vaktcomply/frameworks/ISO27017/enable":                    {},
	"POST /api/v1/vaktcomply/frameworks/ISO27018/enable":                    {},
	"POST /api/v1/vaktcomply/frameworks/ISO42001/enable":                    {},
	"POST /api/v1/vaktcomply/frameworks/TISAX/enable":                       {},
	"PUT /api/v1/vaktcomply/frameworks/dora/variant":                        {},
	"POST /api/v1/vaktcomply/frameworks/install":                            {},
	"POST /api/v1/vaktcomply/incidents":                                     {},
	"PATCH /api/v1/vaktcomply/incidents/:id":                                {},
	"POST /api/v1/vaktcomply/incidents/:id/assess-reportability":            {},
	"POST /api/v1/vaktcomply/incidents/:id/capas":                           {},
	"POST /api/v1/vaktcomply/incidents/:id/classify-reporting":              {},
	"POST /api/v1/vaktcomply/incidents/:id/collab-tasks":                    {},
	"POST /api/v1/vaktcomply/incidents/:id/comments":                        {},
	"POST /api/v1/vaktcomply/incidents/:id/mark-reported":                   {},
	"POST /api/v1/vaktcomply/incidents/:id/nis2/assess":                     {},
	"POST /api/v1/vaktcomply/incidents/:id/nis2/submit/:stage":              {},
	"POST /api/v1/vaktcomply/incidents/:id/reports":                         {},
	"POST /api/v1/vaktcomply/interested-parties":                            {},
	"DELETE /api/v1/vaktcomply/interested-parties/:id":                      {},
	"PUT /api/v1/vaktcomply/interested-parties/:id":                         {},
	"POST /api/v1/vaktcomply/interested-parties/seed-defaults":              {},
	"POST /api/v1/vaktcomply/isms-scope":                                    {},
	"POST /api/v1/vaktcomply/isms-scope/approve":                            {},
	"POST /api/v1/vaktcomply/management-reviews":                            {},
	"POST /api/v1/vaktcomply/management-reviews/:id/approve":                {},
	"PATCH /api/v1/vaktcomply/management-reviews/:id/inputs":                {},
	"PATCH /api/v1/vaktcomply/management-reviews/:id/outputs":               {},
	"POST /api/v1/vaktcomply/milestones":                                    {},
	"DELETE /api/v1/vaktcomply/milestones/:id":                              {},
	"PUT /api/v1/vaktcomply/milestones/:id":                                 {},
	"POST /api/v1/vaktcomply/nis2-assessment/migrate-from-anonymous":        {},
	"POST /api/v1/vaktcomply/nis2-assessment/multi/:id/answer":              {},
	"POST /api/v1/vaktcomply/nis2-assessment/multi/start":                   {},
	"POST /api/v1/vaktcomply/nis2-assessment/pdf":                           {},
	"PATCH /api/v1/vaktcomply/org-sector":                                   {},
	"PUT /api/v1/vaktcomply/org/approval-setting":                           {},
	"POST /api/v1/vaktcomply/pentests":                                      {},
	"DELETE /api/v1/vaktcomply/pentests/:id":                                {},
	"PATCH /api/v1/vaktcomply/pentests/:id":                                 {},
	"POST /api/v1/vaktcomply/physical-templates/:code/apply":                {},
	"POST /api/v1/vaktcomply/policies":                                      {},
	"PATCH /api/v1/vaktcomply/policies/:id":                                 {},
	"POST /api/v1/vaktcomply/policies/:id/collab-tasks":                     {},
	"POST /api/v1/vaktcomply/policies/:id/comments":                         {},
	"POST /api/v1/vaktcomply/policies/generate-draft":                       {},
	"POST /api/v1/vaktcomply/policy-templates/:slug/apply":                  {},
	"POST /api/v1/vaktcomply/protection-needs/assessments":                  {},
	"DELETE /api/v1/vaktcomply/protection-needs/assessments/:id":            {},
	"PATCH /api/v1/vaktcomply/protection-needs/assessments/:id":             {},
	"PATCH /api/v1/vaktcomply/protection-needs/assessments/:id/asset-link":  {},
	"POST /api/v1/vaktcomply/protection-needs/assessments/:id/finalize":     {},
	"POST /api/v1/vaktcomply/questionnaires":                                {},
	"DELETE /api/v1/vaktcomply/questionnaires/:id":                          {},
	"PATCH /api/v1/vaktcomply/questionnaires/:id":                           {},
	"POST /api/v1/vaktcomply/questionnaires/:id/questions":                  {},
	"DELETE /api/v1/vaktcomply/questionnaires/:id/questions/:qid":           {},
	"PATCH /api/v1/vaktcomply/questionnaires/:id/questions/:qid":            {},
	"POST /api/v1/vaktcomply/questionnaires/:id/questions/reorder":          {},
	"POST /api/v1/vaktcomply/reassess":                                      {},
	"POST /api/v1/vaktcomply/reassess/:id/answer":                           {},
	"POST /api/v1/vaktcomply/resilience-tests":                              {},
	"DELETE /api/v1/vaktcomply/resilience-tests/:id":                        {},
	"PATCH /api/v1/vaktcomply/resilience-tests/:id":                         {},
	"POST /api/v1/vaktcomply/resilience-tests/:id/link-evidence":            {},
	"POST /api/v1/vaktcomply/risks":                                         {},
	"DELETE /api/v1/vaktcomply/risks/:id":                                   {},
	"PATCH /api/v1/vaktcomply/risks/:id":                                    {},
	"POST /api/v1/vaktcomply/risks/:id/accept":                              {},
	"POST /api/v1/vaktcomply/risks/:id/collab-tasks":                        {},
	"POST /api/v1/vaktcomply/risks/:id/comments":                            {},
	"POST /api/v1/vaktcomply/risks/:id/controls":                            {},
	"DELETE /api/v1/vaktcomply/risks/:id/controls/:controlId":               {},
	"PATCH /api/v1/vaktcomply/risks/:id/residual":                           {},
	"PATCH /api/v1/vaktcomply/risks/:id/treatment":                          {},
	"PATCH /api/v1/vaktcomply/soa/:control_id":                              {},
	"POST /api/v1/vaktcomply/soa/approve":                                   {},
	"PUT /api/v1/vaktcomply/soa/entries/:control_ref":                       {},
	"POST /api/v1/vaktcomply/soa/init":                                      {},
	"POST /api/v1/vaktcomply/suppliers":                                     {},
	"DELETE /api/v1/vaktcomply/suppliers/:id":                               {},
	"PATCH /api/v1/vaktcomply/suppliers/:id":                                {},
	"POST /api/v1/vaktcomply/suppliers/:id/risks":                           {},
	"DELETE /api/v1/vaktcomply/suppliers/:id/risks/:riskId":                 {},
	"POST /api/v1/vaktcomply/suppliers/import-csv":                          {},
	"POST /api/v1/vaktcomply/threat-catalog/create-risk":                    {},
	"POST /api/v1/vaktcomply/verinice-import/commit":                        {},
	"POST /api/v1/vaktcomply/verinice-import/preview":                       {},
}

// readOnlyMethods never change state and are always let through.
var readOnlyMethods = map[string]struct{}{
	http.MethodGet:     {},
	http.MethodHead:    {},
	http.MethodOptions: {},
}

// WriteAllowed reports whether a demo visitor may call method on the route
// template routePath. Read-only methods are always allowed.
func WriteAllowed(method, routePath string) bool {
	if _, ok := readOnlyMethods[method]; ok {
		return true
	}
	_, ok := AllowedWrites[method+" "+routePath]
	return ok
}

// Guard returns Echo middleware that, when demoMode is true, answers every
// write outside AllowedWrites with 403 DEMO_RESTRICTED. With demoMode false it
// passes every request through unchanged.
//
// It must be registered with e.Use (not e.Pre): Echo routes before running
// e.Use middleware, so c.Path() is the matched route template. An unmatched
// path has no template and is therefore refused as well.
func Guard(demoMode bool) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		if !demoMode {
			return next
		}
		return func(c echo.Context) error {
			if WriteAllowed(c.Request().Method, c.Path()) {
				return next(c)
			}
			return c.JSON(http.StatusForbidden, map[string]string{
				"error": RestrictedMessage,
				"code":  "DEMO_RESTRICTED",
			})
		}
	}
}
