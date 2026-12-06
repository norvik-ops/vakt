// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package ai

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
)

// RequireAIRateAndQuota is the one load gate in front of every LLM-producing
// route: per-minute rate limit (VAKT_AI_RATE_LIMIT_RPM) and daily token quota
// (VAKT_AI_DAILY_TOKEN_LIMIT_PER_ORG) per organisation, in every tier.
//
// Why a middleware: until 2026-12-06 the checks lived inside gateAndGenerate
// (/ai/report, /ai/advice) and inline in ChatStream. Four routes called the
// client directly and were limited by nothing but the Community monthly cap —
// which the Community/Pro cut removed, and which never applied to Pro. A
// local model is CPU-bound, so an unbounded route is a resource-exhaustion
// path (R1-SEC-14). The gate hangs on the route, like license.Require. It is
// not inherited automatically: the route-wiring test (ratequota_test.go)
// walks Echo's route table and fails for any POST under /ai/ without it.
//
// Responses keep the codes ChatStream used before: 503
// AI_USAGE_CHECK_UNAVAILABLE on a backend outage (fail-closed, ADR-0044),
// 429 AI_RATE_LIMITED with Retry-After, 403 AI_QUOTA_EXCEEDED.
//
// The agent run (/ai/agent/run) keeps its own checks in AgentRunner.Run;
// gating it here as well would count it twice.
func RequireAIRateAndQuota(svc *Service) echo.MiddlewareFunc {
	if svc == nil {
		return rateAndQuota(nil, "", false)
	}
	return rateAndQuota(svc.usage, svc.model, false)
}

// NewLoadGate builds the same gate for LLM callers outside this package —
// today POST /vaktcomply/policies/generate-draft, which calls the AI client
// from the vaktcomply policy service (R1-SEC-14). Those handlers do not record
// usage themselves, so the gate writes one ai_usage row after a successful
// (2xx) response. Tokens are unknown at that layer and stay NULL: such calls
// count for the rate limit and the monthly statistic, not for the token quota.
// Without Redis (dev, tests) the gate is a no-op, like RegisterWithOptions.
func NewLoadGate(db *pgxpool.Pool, model string, opts RegisterOptions) echo.MiddlewareFunc {
	if opts.Redis == nil {
		return rateAndQuota(nil, "", true)
	}
	tracker := NewUsageTracker(opts.Redis, db, UsageTrackerConfig{
		RateLimitRPM:     opts.RateLimitRPM,
		DailyTokenLimit:  opts.DailyTokenLimit,
		CostPerMTokenIn:  opts.CostPerMTokenIn,
		CostPerMTokenOut: opts.CostPerMTokenOut,
	}).WithFailOpenOnOutage(opts.FailOpenOnOutage)
	return rateAndQuota(tracker, model, true)
}

func rateAndQuota(usage *UsageTracker, model string, recordAfter bool) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if usage == nil {
				return next(c)
			}
			orgID, _ := c.Get("org_id").(string)
			ctx := c.Request().Context()
			tag := c.Path()

			if err := usage.CheckRateLimit(ctx, orgID); err != nil {
				if errors.Is(err, ErrUsageCheckUnavailable) {
					return usageUnavailable(c)
				}
				usage.Record(ctx, UsageRecord{OrgID: orgID, Model: model, Status: "rate_limited", RequestID: tag})
				retryAfter := 60 - (time.Now().UTC().Unix() % 60)
				c.Response().Header().Set("Retry-After", fmt.Sprintf("%d", retryAfter))
				return c.JSON(http.StatusTooManyRequests, map[string]string{
					"error": "AI rate limit exceeded", "code": "AI_RATE_LIMITED",
				})
			}
			if err := usage.CheckDailyQuota(ctx, orgID); err != nil {
				if errors.Is(err, ErrUsageCheckUnavailable) {
					return usageUnavailable(c)
				}
				usage.Record(ctx, UsageRecord{OrgID: orgID, Model: model, Status: "rate_limited", RequestID: tag})
				return c.JSON(http.StatusForbidden, map[string]string{
					"error": "AI daily quota exceeded", "code": "AI_QUOTA_EXCEEDED",
				})
			}
			start := time.Now()
			err := next(c)
			if recordAfter && err == nil {
				if st := c.Response().Status; st >= 200 && st < 300 {
					usage.Record(ctx, UsageRecord{
						OrgID: orgID, Model: model, Status: "ok", RequestID: tag,
						DurationMs: int(time.Since(start).Milliseconds()),
					})
				}
			}
			return err
		}
	}
}

func usageUnavailable(c echo.Context) error {
	return c.JSON(http.StatusServiceUnavailable, map[string]string{
		"error": "AI temporarily unavailable. Please retry shortly.",
		"code":  "AI_USAGE_CHECK_UNAVAILABLE",
	})
}
