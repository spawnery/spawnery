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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"testing"
)

func TestParseGrant(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    Grant
		wantErr bool
	}{
		{
			name: "cluster-wide console with multi-word group",
			raw:  "console:authentik Admins",
			want: Grant{Role: RoleConsole, Namespace: "", Group: "authentik Admins"},
		},
		{
			name: "namespace-scoped logs with spaces and slashes in group",
			raw:  "logs@minecraft-staging:MC Devs / Ops",
			want: Grant{Role: RoleLogs, Namespace: "minecraft-staging", Group: "MC Devs / Ops"},
		},
		{
			name: "group containing colon keeps everything after first colon",
			raw:  "operate@prod:org:team:ops",
			want: Grant{Role: RoleOperate, Namespace: "prod", Group: "org:team:ops"},
		},
		{
			name: "trims surrounding whitespace on group",
			raw:  "view:  viewers  ",
			want: Grant{Role: RoleView, Namespace: "", Group: "viewers"},
		},
		{
			name:    "unknown role",
			raw:     "admin:admins",
			wantErr: true,
		},
		{
			name:    "empty role",
			raw:     ":admins",
			wantErr: true,
		},
		{
			name:    "missing colon",
			raw:     "view-admins",
			wantErr: true,
		},
		{
			name:    "empty group",
			raw:     "view:",
			wantErr: true,
		},
		{
			name:    "whitespace-only group",
			raw:     "view:   ",
			wantErr: true,
		},
		{
			name:    "empty namespace after at-sign",
			raw:     "view@:admins",
			wantErr: true,
		},
		{
			name:    "invalid DNS-1123 namespace with uppercase",
			raw:     "logs@Staging:devs",
			wantErr: true,
		},
		{
			name:    "invalid DNS-1123 namespace with underscore",
			raw:     "logs@mc_staging:devs",
			wantErr: true,
		},
		{
			name:    "invalid DNS-1123 namespace with extra at-sign",
			raw:     "logs@a@b:devs",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseGrant(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseGrant(%q) = %+v, want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseGrant(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseGrant(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestAuthConfigValidate(t *testing.T) {
	validGrant := Grant{Role: RoleView, Group: "viewers"}

	tests := []struct {
		name    string
		cfg     AuthConfig
		wantErr bool
	}{
		{
			name: "valid config",
			cfg: AuthConfig{
				UserHeader:      "X-authentik-username",
				GroupsHeader:    "X-authentik-groups",
				GroupsSeparator: "|",
				Grants:          []Grant{validGrant},
			},
		},
		{
			name: "missing user header",
			cfg: AuthConfig{
				GroupsHeader: "X-authentik-groups",
				Grants:       []Grant{validGrant},
			},
			wantErr: true,
		},
		{
			name: "missing groups header",
			cfg: AuthConfig{
				UserHeader: "X-authentik-username",
				Grants:     []Grant{validGrant},
			},
			wantErr: true,
		},
		{
			name: "no grants",
			cfg: AuthConfig{
				UserHeader:   "X-authentik-username",
				GroupsHeader: "X-authentik-groups",
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("Validate() = nil, want error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate() unexpected error: %v", err)
			}
		})
	}
}

func TestRoleLatticeAndNamespaceScoping(t *testing.T) {
	cfg := AuthConfig{
		UserHeader:      "X-authentik-username",
		GroupsHeader:    "X-authentik-groups",
		GroupsSeparator: "|",
		Grants: []Grant{
			{Role: RoleView, Group: "viewers"},
			{Role: RoleLogs, Group: "loggers"},
			{Role: RoleOperate, Group: "operators"},
			{Role: RoleConsole, Group: "consolers"},
			{Role: RoleWatch, Group: "watchers"},
			{Role: RoleOperate, Namespace: "staging", Group: "staging-ops"},
		},
	}

	tests := []struct {
		name      string
		groups    []string
		namespace string
		watchNS   string
		want      []Role
		wantAny   bool
	}{
		{
			name:      "view grants only view",
			groups:    []string{"viewers"},
			namespace: "prod",
			want:      []Role{RoleView},
			wantAny:   true,
		},
		{
			name:      "logs grants view and logs, not operate",
			groups:    []string{"loggers"},
			namespace: "prod",
			want:      []Role{RoleView, RoleLogs},
			wantAny:   true,
		},
		{
			name:      "operate grants view and operate, not logs",
			groups:    []string{"operators"},
			namespace: "prod",
			want:      []Role{RoleView, RoleOperate},
			wantAny:   true,
		},
		{
			name:      "console grants all four roles",
			groups:    []string{"consolers"},
			namespace: "prod",
			want:      []Role{RoleView, RoleLogs, RoleOperate, RoleConsole},
			wantAny:   true,
		},
		{
			name:      "watch grants view and watch only",
			groups:    []string{"watchers"},
			namespace: "prod",
			want:      []Role{RoleView, RoleWatch},
			wantAny:   true,
		},
		{
			name:      "union of logs and operate grants three without console",
			groups:    []string{"loggers", "operators"},
			namespace: "prod",
			want:      []Role{RoleView, RoleLogs, RoleOperate},
			wantAny:   true,
		},
		{
			name:      "namespace-scoped grant applies to matching namespace",
			groups:    []string{"staging-ops"},
			namespace: "staging",
			want:      []Role{RoleView, RoleOperate},
			wantAny:   true,
		},
		{
			name:      "namespace-scoped grant does not apply to other namespace",
			groups:    []string{"staging-ops"},
			namespace: "prod",
			want:      []Role{},
			wantAny:   true,
		},
		{
			name:      "watch namespace blocks access to other namespaces",
			groups:    []string{"consolers"},
			namespace: "other",
			watchNS:   "prod",
			want:      []Role{},
			wantAny:   true,
		},
		{
			name:      "watch namespace denies HasAnyAccess when grant is only for another namespace",
			groups:    []string{"staging-ops"},
			namespace: "prod",
			watchNS:   "prod",
			want:      []Role{},
			wantAny:   false,
		},
		{
			name:      "unmatched group has no capabilities",
			groups:    []string{"strangers"},
			namespace: "prod",
			want:      []Role{},
			wantAny:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := cfg
			c.WatchNamespace = tc.watchNS
			p := Principal{User: "alice", Groups: tc.groups}

			caps := p.Capabilities(tc.namespace, c)
			if got := caps.List(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Capabilities(%q).List() = %v, want %v", tc.namespace, got, tc.want)
			}
			for _, role := range []Role{RoleView, RoleLogs, RoleOperate, RoleConsole, RoleWatch} {
				wantHas := false
				for _, w := range tc.want {
					if w == role {
						wantHas = true
					}
				}
				if caps.Has(role) != wantHas {
					t.Fatalf("Capabilities(%q).Has(%q) = %v, want %v", tc.namespace, role, caps.Has(role), wantHas)
				}
			}
			if gotAny := p.HasAnyAccess(c); gotAny != tc.wantAny {
				t.Fatalf("HasAnyAccess() = %v, want %v", gotAny, tc.wantAny)
			}
		})
	}
}

func TestMiddlewareGroupExtraction(t *testing.T) {
	tests := []struct {
		name       string
		separator  string
		headerVals []string
		wantGroups []string
	}{
		{
			name:       "authentik pipe separator with multi-word groups and deduplication",
			separator:  "|",
			headerVals: []string{"authentik Admins|MC Devs / Ops| |authentik Admins", "Extra Group|MC Devs / Ops"},
			wantGroups: []string{"authentik Admins", "MC Devs / Ops", "Extra Group"},
		},
		{
			name:       "comma separator",
			separator:  ",",
			headerVals: []string{"ops, devs , viewers"},
			wantGroups: []string{"ops", "devs", "viewers"},
		},
		{
			name:       "empty separator treats each header line as one group",
			separator:  "",
			headerVals: []string{"Team, A | One", "  Team B  ", ""},
			wantGroups: []string{"Team, A | One", "Team B"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := AuthConfig{
				UserHeader:      "X-authentik-username",
				GroupsHeader:    "X-authentik-groups",
				GroupsSeparator: tc.separator,
				Grants:          []Grant{{Role: RoleView, Group: tc.wantGroups[0]}},
			}

			var gotPrincipal Principal
			var ok bool
			h := cfg.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPrincipal, ok = PrincipalFromContext(r.Context())
				w.WriteHeader(http.StatusOK)
			}))

			req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
			req.Header.Set("X-authentik-username", "  paul  ")
			for _, v := range tc.headerVals {
				req.Header.Add("X-authentik-groups", v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
			}
			if !ok {
				t.Fatalf("PrincipalFromContext returned ok=false")
			}
			if gotPrincipal.User != "paul" {
				t.Fatalf("User = %q, want %q", gotPrincipal.User, "paul")
			}
			if !reflect.DeepEqual(gotPrincipal.Groups, tc.wantGroups) {
				t.Fatalf("Groups = %v, want %v", gotPrincipal.Groups, tc.wantGroups)
			}
		})
	}
}

func TestMiddlewareTrustedProxies(t *testing.T) {
	cfg := AuthConfig{
		UserHeader:      "X-authentik-username",
		GroupsHeader:    "X-authentik-groups",
		GroupsSeparator: "|",
		Grants:          []Grant{{Role: RoleConsole, Group: "admins"}},
		TrustedProxies: []netip.Prefix{
			netip.MustParsePrefix("10.42.0.0/16"),
			netip.MustParsePrefix("fd00::/8"),
		},
	}

	called := false
	h := cfg.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))

	t.Run("peer inside CIDR is allowed", func(t *testing.T) {
		called = false
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.RemoteAddr = "10.42.1.5:54321"
		req.Header.Set("X-authentik-username", "alice")
		req.Header.Set("X-authentik-groups", "admins")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || !called {
			t.Fatalf("status = %d, called = %v, want 200 and called=true", rec.Code, called)
		}
	})

	t.Run("IPv4-mapped IPv6 peer inside IPv4 CIDR is allowed", func(t *testing.T) {
		called = false
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.RemoteAddr = "[::ffff:10.42.2.9]:44321"
		req.Header.Set("X-authentik-username", "alice")
		req.Header.Set("X-authentik-groups", "admins")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || !called {
			t.Fatalf("status = %d, called = %v, want 200 and called=true", rec.Code, called)
		}
	})

	t.Run("peer outside CIDR is rejected with 403 even with valid headers", func(t *testing.T) {
		called = false
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.RemoteAddr = "192.168.1.50:12345"
		req.Header.Set("X-authentik-username", "alice")
		req.Header.Set("X-authentik-groups", "admins")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden || called {
			t.Fatalf("status = %d, called = %v, want 403 and called=false", rec.Code, called)
		}
		assertSecurityHeaders(t, rec)
		assertJSONError(t, rec)
	})

	t.Run("peer outside CIDR is rejected before reading user header (403 not 401)", func(t *testing.T) {
		called = false
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.RemoteAddr = "192.168.1.50:12345"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})

	t.Run("unparseable RemoteAddr is rejected with 403", func(t *testing.T) {
		called = false
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.RemoteAddr = "not-an-ip"
		req.Header.Set("X-authentik-username", "alice")
		req.Header.Set("X-authentik-groups", "admins")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden || called {
			t.Fatalf("status = %d, called = %v, want 403 and called=false", rec.Code, called)
		}
	})
}

func TestMiddlewareAuthErrorsAndFormats(t *testing.T) {
	cfg := AuthConfig{
		UserHeader:      "X-authentik-username",
		GroupsHeader:    "X-authentik-groups",
		GroupsSeparator: "|",
		Grants:          []Grant{{Role: RoleView, Namespace: "secret-net", Group: "viewers"}},
	}

	h := cfg.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	t.Run("missing user header on API returns 401 JSON with security headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		assertSecurityHeaders(t, rec)
		assertJSONError(t, rec)
	})

	t.Run("missing user header on browser path returns 401 HTML with security headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		assertSecurityHeaders(t, rec)
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("Content-Type = %q, want text/html", ct)
		}
		if !strings.Contains(rec.Body.String(), "<!doctype html>") {
			t.Fatalf("expected HTML body, got %q", rec.Body.String())
		}
	})

	t.Run("unmapped user returns 403 and does not leak namespace name", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		req.Header.Set("X-authentik-username", "bob")
		req.Header.Set("X-authentik-groups", "unrelated")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		assertSecurityHeaders(t, rec)
		assertJSONError(t, rec)
		if strings.Contains(rec.Body.String(), "secret-net") {
			t.Fatalf("403 body leaked namespace name: %s", rec.Body.String())
		}
	})
}

func TestMiddlewareCSRFProtection(t *testing.T) {
	cfg := AuthConfig{
		UserHeader:      "X-authentik-username",
		GroupsHeader:    "X-authentik-groups",
		GroupsSeparator: "|",
		Grants:          []Grant{{Role: RoleOperate, Group: "ops"}},
	}

	h := cfg.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	authedReq := func(method, target string) *http.Request {
		req := httptest.NewRequest(method, target, nil)
		req.Header.Set("X-authentik-username", "alice")
		req.Header.Set("X-authentik-groups", "ops")
		return req
	}

	t.Run("GET SSE without X-Spawnery-UI is allowed", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, authedReq(http.MethodGet, "/api/v1/networks/prod/events"))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", rec.Code)
		}
		assertSecurityHeaders(t, rec)
	})

	t.Run("HEAD without X-Spawnery-UI is allowed", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, authedReq(http.MethodHead, "/api/v1/me"))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", rec.Code)
		}
	})

	t.Run("POST without X-Spawnery-UI is rejected with 403 JSON", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, authedReq(http.MethodPost, "/api/v1/networks/prod/instances/lobby-1/retire"))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		assertSecurityHeaders(t, rec)
		assertJSONError(t, rec)
	})

	t.Run("DELETE without X-Spawnery-UI is rejected with 403 JSON", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, authedReq(http.MethodDelete, "/api/v1/networks/prod/groups/lobby/scale"))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		assertJSONError(t, rec)
	})

	t.Run("POST with X-Spawnery-UI=1 and cross-site Sec-Fetch-Site is rejected with 403 JSON", func(t *testing.T) {
		req := authedReq(http.MethodPost, "/api/v1/networks/prod/instances/lobby-1/retire")
		req.Header.Set("X-Spawnery-UI", "1")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		assertSecurityHeaders(t, rec)
		assertJSONError(t, rec)
	})

	t.Run("POST with X-Spawnery-UI=1 and same-origin Sec-Fetch-Site is allowed", func(t *testing.T) {
		req := authedReq(http.MethodPost, "/api/v1/networks/prod/instances/lobby-1/retire")
		req.Header.Set("X-Spawnery-UI", "1")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204 (body: %s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("POST without Sec-Fetch-Site matching X-Forwarded-Host is allowed", func(t *testing.T) {
		req := authedReq(http.MethodPost, "/api/v1/networks/prod/instances/lobby-1/retire")
		req.Host = "spawnery-operator-web.spawnery-system.svc:8082"
		req.Header.Set("Origin", "http://100.68.70.202:8082")
		req.Header.Set("X-Forwarded-Host", "100.68.70.202:8082, internal-proxy.local")
		req.Header.Set("X-Spawnery-UI", "1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204 (body: %s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("POST without Sec-Fetch-Site matching X-Forwarded-Host plus X-Forwarded-Port is allowed", func(t *testing.T) {
		cases := []struct {
			name   string
			origin string
			xfh    string
			xfp    string
		}{
			{
				name:   "hostname",
				origin: "http://panel.internal:8082",
				xfh:    "panel.internal",
				xfp:    "8082",
			},
			{
				name:   "bracketed IPv6",
				origin: "http://[fd00::1]:8082",
				xfh:    "[fd00::1]",
				xfp:    "8082",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := authedReq(http.MethodPost, "/api/v1/networks/prod/instances/lobby-1/retire")
				req.Host = "127.0.0.1:8082"
				req.Header.Set("Origin", tc.origin)
				req.Header.Set("X-Forwarded-Host", tc.xfh)
				req.Header.Set("X-Forwarded-Port", tc.xfp)
				req.Header.Set("X-Spawnery-UI", "1")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)

				if rec.Code != http.StatusNoContent {
					t.Fatalf("status = %d, want 204 (body: %s)", rec.Code, rec.Body.String())
				}
			})
		}
	})

	t.Run("POST without Sec-Fetch-Site mismatched against X-Forwarded-Host is rejected", func(t *testing.T) {
		for _, origin := range []string{"http://127.0.0.1:18082", "http://evil.example:8082"} {
			t.Run(origin, func(t *testing.T) {
				req := authedReq(http.MethodPost, "/api/v1/networks/prod/instances/lobby-1/retire")
				req.Host = "127.0.0.1:18082"
				req.Header.Set("X-Forwarded-Host", "100.68.70.202:8082")
				req.Header.Set("Origin", origin)
				req.Header.Set("X-Spawnery-UI", "1")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)

				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403 (body: %s)", rec.Code, rec.Body.String())
				}
				assertSecurityHeaders(t, rec)
				assertJSONError(t, rec)
			})
		}
	})

	t.Run("POST with cross-site Sec-Fetch-Site is rejected even when Origin matches X-Forwarded-Host", func(t *testing.T) {
		req := authedReq(http.MethodPost, "/api/v1/networks/prod/instances/lobby-1/retire")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Origin", "http://100.68.70.202:8082")
		req.Header.Set("X-Forwarded-Host", "100.68.70.202:8082")
		req.Header.Set("X-Spawnery-UI", "1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (body: %s)", rec.Code, rec.Body.String())
		}
		assertSecurityHeaders(t, rec)
		assertJSONError(t, rec)
	})
}

func assertSecurityHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	wantCSP := "default-src 'self'; connect-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
	if got := rec.Header().Get("Content-Security-Policy"); got != wantCSP {
		t.Fatalf("Content-Security-Policy = %q, want %q", got, wantCSP)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
}

func assertJSONError(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not valid JSON (%v): %q", err, rec.Body.String())
	}
	if payload.Error == "" {
		t.Fatalf("expected non-empty error field in %q", rec.Body.String())
	}
}
