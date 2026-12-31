package router

import (
	"github.com/gin-gonic/gin"

	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
)

// FeatureGate is one row of the commercial feature policy: a bounded feature
// id from the v1 vocabulary and the existing route groups it protects.
type FeatureGate struct {
	Feature string
	// RouteGroups documents the existing routes the feature guards. The
	// guards are applied to exactly these groups in the Bind functions.
	RouteGroups []string
}

// FeatureGatePolicy is the single documented table mapping existing route
// groups to commercial feature ids.
//
//	| Feature               | Existing route groups                                            |
//	| sso                   | /api/admin/oauth/* (provider management only)                    |
//	| audit                 | /api/admin/audit_conn/*, /api/admin/audit_file/*,                 |
//	|                       | /api/admin/org/audit_conn/*, /api/admin/org/audit_file/*          |
//	| web_client            | /webclient/*, /webclient-config/index.js, /ws/id, /ws/relay,      |
//	|                       | /api/shared-peer, /api/server-config,                            |
//	|                       | /api/admin/address_book/shareByWebClient                         |
//	| custom_client_builder | /api/admin/custom_build/*, /api/admin/custom_preset/*,            |
//	|                       | /api/admin/github_build_config/*                                  |
//	| address_book          | /api/admin/address_book_collection/*,                             |
//	|                       | /api/admin/address_book_collection_rule/*,                       |
//	|                       | /api/admin/my/address_book_collection/*,                         |
//	|                       | /api/admin/my/address_book_collection_rule/*                     |
//	| device_groups         | /api/admin/group/*, /api/admin/device_group/*,                    |
//	|                       | /api/admin/org/group/*, /api/admin/org/device_group/*             |
//	| api_tokens            | /api/admin/user_token/*                                          |
//	| multi_user            | /api/admin/user/* (directory and account administration),        |
//	|                       | /api/admin/org/users/* mutations (read /api/admin/org/users is not gated) |
//
// LDAP administration is the commercial ldap feature too, but it is enforced
// by the product-setting service (ldap.* keys only) rather than a route guard.
// LDAP sign-in is never gated.
//
// The activation profile "off" ignores this table entirely: every route
// behaves exactly as before commercial mode.
//
// Never gated here - these are login entries or always-on security surfaces,
// not tariff features: local login, LDAP authentication, and the OIDC login
// entry (/api/oidc/*, /api/oauth/* callbacks, /api/admin/oidc/*,
// /api/admin/oauth/{confirm,bind,bindConfirm,unbind,info}), 2FA, password
// reset, ACL enforcement, the admin console, license management and the audit
// write endpoints (server-side audit logging always stays on). SSO/LDAP
// sign-in therefore works at every profile/license state; only SSO and LDAP
// administration is commercial. The public custom-build capability URLs
// (/api/admin/custom_build/public/*) are deliberately outside the guard too:
// a link already handed to a client keeps working after a downgrade.
//
// Infrastructure and diagnostics administration stays ungated as well:
// /api/admin/server_audit/* (server-observed audit history),
// /api/admin/metrics (the API's own observability snapshot) and
// /api/admin/device_token/* (the device API credential). They are operator
// infrastructure, not commercial features: all stay role-guarded and rate
// limited, with server-audit reads for administrator/auditor (deletes
// administrator-only), metrics for administrator, operator and auditor, and
// device tokens for administrator/operator.
//
// Inside the organization portal the same split applies: /api/admin/org/
// {current,license,dashboard,users,users/detail/*,peer/*,login_log/list,
// server_audit/list} stay ungated, while /api/admin/org/group/list and
// /api/admin/org/device_group/* use device_groups, /api/admin/org/users/*
// mutations use multi_user, and /api/admin/org/audit_conn/list and
// /api/admin/org/audit_file/list use audit.
var FeatureGatePolicy = []FeatureGate{
	{Feature: model.LicenseFeatureSSO, RouteGroups: []string{"/api/admin/oauth/* (provider management only)"}},
	{Feature: model.LicenseFeatureAudit, RouteGroups: []string{
		"/api/admin/audit_conn/*", "/api/admin/audit_file/*",
		"/api/admin/org/audit_conn/*", "/api/admin/org/audit_file/*",
	}},
	{Feature: model.LicenseFeatureWebClient, RouteGroups: []string{
		"/webclient/*", "/webclient-config/index.js", "/ws/id", "/ws/relay",
		"/api/shared-peer", "/api/server-config",
		"/api/admin/address_book/shareByWebClient",
	}},
	{Feature: model.LicenseFeatureCustomClientBuilder, RouteGroups: []string{
		"/api/admin/custom_build/*", "/api/admin/custom_preset/*", "/api/admin/github_build_config/*",
	}},
	{Feature: model.LicenseFeatureAddressBook, RouteGroups: []string{
		"/api/admin/address_book_collection/*", "/api/admin/address_book_collection_rule/*",
		"/api/admin/my/address_book_collection/*", "/api/admin/my/address_book_collection_rule/*",
	}},
	{Feature: model.LicenseFeatureDeviceGroups, RouteGroups: []string{
		"/api/admin/group/*", "/api/admin/device_group/*", "/api/admin/org/group/*",
		"/api/admin/org/device_group/*",
	}},
	{Feature: model.LicenseFeatureAPITokens, RouteGroups: []string{"/api/admin/user_token/*"}},
	{Feature: model.LicenseFeatureMultiUser, RouteGroups: []string{
		"/api/admin/user/* (directory and account administration)",
		"/api/admin/org/users/* (organization user mutations only; read /api/admin/org/users is not gated)",
	}},
}

// featureGuard returns the middleware for one feature id. It panics when the
// id is missing from FeatureGatePolicy: a guard that silently does nothing
// would be a fail-open bug, so the table is authoritative at startup.
func featureGuard(id string) gin.HandlerFunc {
	return lookupFeatureGuard(id, middleware.RequireFeature)
}

// featureGuardNative is featureGuard for native client route groups: the
// rejection keeps the native {"error": ...} response shape.
func featureGuardNative(id string) gin.HandlerFunc {
	return lookupFeatureGuard(id, middleware.RequireFeatureNative)
}

func lookupFeatureGuard(id string, build func(string) gin.HandlerFunc) gin.HandlerFunc {
	for _, gate := range FeatureGatePolicy {
		if gate.Feature == id {
			return build(id)
		}
	}
	panic("router: feature " + id + " is not in FeatureGatePolicy")
}
