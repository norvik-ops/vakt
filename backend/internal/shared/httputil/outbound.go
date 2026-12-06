// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package httputil

import (
	"errors"
	"fmt"
	"net"
	"net/url"

	"github.com/rs/zerolog/log"
)

// privateRanges lists RFC1918/loopback/link-local/IMDS CIDR blocks that must
// not be reached by admin-configurable outbound URLs unless explicitly allowed.
var privateRanges = func() []*net.IPNet {
	cidrs := []string{
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"127.0.0.0/8",
		"::1/128",
		"169.254.0.0/16", // IMDS (AWS, Azure, GCP metadata)
		"fc00::/7",       // IPv6 ULA
		"0.0.0.0/8",
	}
	nets := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		_, n, err := net.ParseCIDR(cidr)
		if err == nil {
			nets = append(nets, n)
		}
	}
	return nets
}()

// ValidateOutboundURL validates an admin-configurable outbound URL for SSRF safety.
//
// Rules (applied regardless of allowPrivate):
//   - URL must be parseable and have a scheme (http or https)
//   - Hostname must resolve to at least one IP
//
// If allowPrivate is false (the default), the resolved IPs must not fall in
// RFC1918/loopback/link-local/IMDS ranges.
//
// When allowPrivate is true, private-IP targets are permitted but a WARN
// log entry is written so that operators can audit intentional exceptions
// (e.g. on-premises Wazuh/Prometheus inside a customer LAN).
//
// Returns a user-visible error message on failure, nil on success.
func ValidateOutboundURL(rawURL string, allowPrivate bool) error {
	u, err := url.ParseRequestURI(rawURL)
	if err != nil {
		// *url.Error quotes the raw URL, credentials included. Keep only the
		// reason; the caller already knows which URL it passed (R1-SEC-13).
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("invalid URL: %w", ue.Err)
		}
		return fmt.Errorf("invalid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("URL must use http or https (got %q)", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("URL has no hostname")
	}

	ips, err := net.LookupHost(host)
	if err != nil {
		// Fail-closed: if DNS resolution fails, reject the URL.
		return fmt.Errorf("hostname %q could not be resolved: %w", host, err)
	}

	for _, ipStr := range ips {
		ip := net.ParseIP(ipStr)
		if ip == nil {
			continue
		}
		for _, n := range privateRanges {
			if n.Contains(ip) {
				if allowPrivate {
					log.Warn().
						Str("url", RedactURL(rawURL)).
						Str("resolved_ip", ipStr).
						Msg("outbound URL resolves to private IP — allowed by allow_private_target flag")
					return nil // caller explicitly opted in
				}
				return fmt.Errorf(
					"URL must not resolve to a private or link-local address (resolved to %s) — "+
						"set allow_private_target=true if this is an intentional internal target",
					ipStr,
				)
			}
		}
	}
	return nil
}

// RedactURL reduces an admin-supplied URL to scheme and host for logs and error
// messages. Such URLs can carry credentials in three places — userinfo
// (https://user:secret@host), the query (?api_key=…) and the path (webhook
// tokens) — so everything except scheme and host is dropped (CWE-532,
// R1-SEC-13). An unparsable URL is not echoed at all.
func RedactURL(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "[ungültige URL]"
	}
	return u.Scheme + "://" + u.Host
}

// ValidateOutboundHostPort validates a "host:port" target (e.g. a syslog/SIEM
// sink) for SSRF safety. Unlike ValidateOutboundURL it expects no scheme.
// Rules: host:port must parse, host must resolve (fail-closed on DNS error),
// and — unless allowPrivate — must not resolve into RFC1918/loopback/IMDS ranges.
// S88-6.
func ValidateOutboundHostPort(hostPort string, allowPrivate bool) error {
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return fmt.Errorf("target must be host:port (%w)", err)
	}
	if host == "" || port == "" {
		return fmt.Errorf("target must include both host and port")
	}
	ips, err := net.LookupHost(host)
	if err != nil {
		return fmt.Errorf("syslog host %q could not be resolved: %w", host, err)
	}
	for _, ipStr := range ips {
		ip := net.ParseIP(ipStr)
		if ip == nil {
			continue
		}
		for _, n := range privateRanges {
			if n.Contains(ip) {
				if allowPrivate {
					log.Warn().Str("target", hostPort).Str("resolved_ip", ipStr).
						Msg("syslog target resolves to private IP — allowed by allow_private flag")
					return nil
				}
				return fmt.Errorf(
					"syslog target must not resolve to a private/link-local address (resolved to %s) — "+
						"set VAKT_AUDIT_SYSLOG_ALLOW_PRIVATE=true for an intentional internal SIEM",
					ipStr,
				)
			}
		}
	}
	return nil
}
