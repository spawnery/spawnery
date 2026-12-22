/*
Copyright paul_wtf.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package webserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

type Role string

const (
	RoleView    Role = "view"
	RoleLogs    Role = "logs"
	RoleOperate Role = "operate"
	RoleConsole Role = "console"
	// RoleWatch shows where every player stands, so no other role implies it.
	RoleWatch Role = "watch"
)

const contentSecurityPolicy = "default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

type CapSet uint8

const (
	capView CapSet = 1 << iota
	capLogs
	capOperate
	capConsole
	capWatch
)

func roleCaps(r Role) CapSet {
	switch r {
	case RoleView:
		return capView
	case RoleLogs:
		return capView | capLogs
	case RoleOperate:
		return capView | capOperate
	case RoleConsole:
		return capView | capLogs | capOperate | capConsole
	case RoleWatch:
		return capView | capWatch
	default:
		return 0
	}
}

func (c CapSet) Has(r Role) bool {
	switch r {
	case RoleView:
		return c&capView != 0
	case RoleLogs:
		return c&capLogs != 0
	case RoleOperate:
		return c&capOperate != 0
	case RoleConsole:
		return c&capConsole != 0
	case RoleWatch:
		return c&capWatch != 0
	default:
		return false
	}
}

func (c CapSet) List() []Role {
	roles := make([]Role, 0, 5)
	if c&capView != 0 {
		roles = append(roles, RoleView)
	}
	if c&capLogs != 0 {
		roles = append(roles, RoleLogs)
	}
	if c&capOperate != 0 {
		roles = append(roles, RoleOperate)
	}
	if c&capConsole != 0 {
		roles = append(roles, RoleConsole)
	}
	if c&capWatch != 0 {
		roles = append(roles, RoleWatch)
	}
	return roles
}

type Grant struct {
	Role      Role
	Namespace string
	Group     string
}

func ParseGrant(raw string) (Grant, error) {
	left, right, ok := strings.Cut(raw, ":")
	if !ok {
		return Grant{}, fmt.Errorf("grant %q must be <role>[@<namespace>]:<group>", raw)
	}
	group := strings.TrimSpace(right)
	if group == "" {
		return Grant{}, fmt.Errorf("grant %q has an empty group", raw)
	}

	rolePart, nsPart, hasNS := strings.Cut(left, "@")
	role := Role(strings.TrimSpace(rolePart))
	if roleCaps(role) == 0 {
		return Grant{}, fmt.Errorf("grant %q has unknown role %q", raw, rolePart)
	}
	if hasNS {
		if errs := validation.IsDNS1123Label(nsPart); len(errs) > 0 {
			return Grant{}, fmt.Errorf("grant %q has invalid namespace %q: %s", raw, nsPart, strings.Join(errs, "; "))
		}
	}

	return Grant{
		Role:      role,
		Namespace: nsPart,
		Group:     group,
	}, nil
}

type AuthConfig struct {
	UserHeader      string
	GroupsHeader    string
	GroupsSeparator string
	Grants          []Grant
	TrustedProxies  []netip.Prefix
	WatchNamespace  string
}

func (c AuthConfig) Validate() error {
	if strings.TrimSpace(c.UserHeader) == "" {
		return errors.New("web user header must not be empty")
	}
	if strings.TrimSpace(c.GroupsHeader) == "" {
		return errors.New("web groups header must not be empty")
	}
	if len(c.Grants) == 0 {
		return errors.New("at least one web role grant is required")
	}
	for _, g := range c.Grants {
		if roleCaps(g.Role) == 0 {
			return fmt.Errorf("unknown web role %q", g.Role)
		}
		if strings.TrimSpace(g.Group) == "" {
			return errors.New("web role grant group must not be empty")
		}
		if g.Namespace != "" {
			if errs := validation.IsDNS1123Label(g.Namespace); len(errs) > 0 {
				return fmt.Errorf("invalid grant namespace %q: %s", g.Namespace, strings.Join(errs, "; "))
			}
		}
	}
	return nil
}

type Principal struct {
	User   string
	Groups []string
}

func (p Principal) Capabilities(namespace string, cfg AuthConfig) CapSet {
	if cfg.WatchNamespace != "" && namespace != cfg.WatchNamespace {
		return 0
	}
	var caps CapSet
	for _, g := range cfg.Grants {
		if g.Namespace != "" && g.Namespace != namespace {
			continue
		}
		if slices.Contains(p.Groups, g.Group) {
			caps |= roleCaps(g.Role)
		}
	}
	return caps
}

func (p Principal) HasAnyAccess(cfg AuthConfig) bool {
	if cfg.WatchNamespace != "" {
		return p.Capabilities(cfg.WatchNamespace, cfg) != 0
	}
	for _, g := range cfg.Grants {
		if roleCaps(g.Role) != 0 && slices.Contains(p.Groups, g.Group) {
			return true
		}
	}
	return false
}

type principalContextKey struct{}

func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, p)
}

func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalContextKey{}).(Principal)
	return p, ok
}

func (c AuthConfig) Middleware(next http.Handler) http.Handler {
	cop := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")

		if len(c.TrustedProxies) > 0 && !isTrustedPeer(r.RemoteAddr, c.TrustedProxies) {
			writeAuthError(w, r, http.StatusForbidden, "forbidden")
			return
		}

		user := strings.TrimSpace(r.Header.Get(c.UserHeader))
		if user == "" {
			writeAuthError(w, r, http.StatusUnauthorized, "authentication required")
			return
		}

		principal := Principal{
			User:   user,
			Groups: extractGroups(r.Header.Values(c.GroupsHeader), c.GroupsSeparator),
		}
		if !principal.HasAnyAccess(c) {
			writeAuthError(w, r, http.StatusForbidden, "forbidden")
			return
		}

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if err := checkCrossOrigin(cop, r); err != nil {
				writeAuthError(w, r, http.StatusForbidden, "cross-origin request rejected")
				return
			}
			if r.Header.Get("X-Spawnery-UI") != "1" {
				writeAuthError(w, r, http.StatusForbidden, "missing X-Spawnery-UI header")
				return
			}
		}

		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), principal)))
	})
}

func checkCrossOrigin(cop *http.CrossOriginProtection, r *http.Request) error {
	xfh := firstForwardedValue(r, "X-Forwarded-Host")
	if xfh == "" {
		return cop.Check(r)
	}
	r2 := *r
	r2.Host = xfh
	err := cop.Check(&r2)
	if err == nil {
		return nil
	}
	if _, _, splitErr := net.SplitHostPort(xfh); splitErr != nil {
		if xfp := firstForwardedValue(r, "X-Forwarded-Port"); xfp != "" {
			host := strings.TrimSuffix(strings.TrimPrefix(xfh, "["), "]")
			r2.Host = net.JoinHostPort(host, xfp)
			return cop.Check(&r2)
		}
	}
	return err
}

func firstForwardedValue(r *http.Request, header string) string {
	for _, line := range r.Header.Values(header) {
		for part := range strings.SplitSeq(line, ",") {
			if v := strings.TrimSpace(part); v != "" {
				return v
			}
		}
	}
	return ""
}

func isTrustedPeer(remoteAddr string, prefixes []netip.Prefix) bool {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func extractGroups(values []string, sep string) []string {
	var groups []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		g := strings.TrimSpace(raw)
		if g == "" {
			return
		}
		if _, dup := seen[g]; dup {
			return
		}
		seen[g] = struct{}{}
		groups = append(groups, g)
	}
	for _, line := range values {
		if sep == "" {
			add(line)
			continue
		}
		for part := range strings.SplitSeq(line, sep) {
			add(part)
		}
	}
	return groups
}

func writeAuthError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(struct {
			Error string `json:"error"`
		}{Error: msg})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	title := fmt.Sprintf("%d %s", status, http.StatusText(status))
	_, _ = fmt.Fprintf(w, "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><title>%s</title></head><body><h1>%s</h1><p>%s</p></body></html>\n",
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(msg))
}
