// Package plugin implements client Key authentication and admission without
// taking over the host's other authentication providers.
package plugin

import (
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const PluginID = "cliproxyapi-observer"
const PluginName = "Observer"
const GitHubRepository = "https://github.com/fengwk/cliproxyapi-observer"
const AuthIdentifier = "observer"
const AccessProvider = "plugin:" + PluginID + ":" + AuthIdentifier

var Version = "1.2.0"

func Metadata() pluginapi.Metadata {
	return pluginapi.Metadata{Name: PluginName, Version: Version, Author: "fengwk", GitHubRepository: GitHubRepository, ConfigFields: []pluginapi.ConfigField{
		{Name: "enabled", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Enable client Key authentication and accounting (default true)."},
		{Name: "db", Type: pluginapi.ConfigFieldTypeString, Description: "Database path (default data/cliproxyapi-observer-v2.db)."},
		{Name: "inspect_request_body", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Receive request bodies for requestBody price conditions and body capture (default true). false asks CPA v8.0.44+ to stop sending them, which removes the per-request body encoding and copy; both features then see no body."},
	}}
}

type registration struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginapi.Metadata `json:"metadata"`
	Capabilities  map[string]bool    `json:"capabilities"`
}

// Body omission needs a plugin that registers at least bodyOmitSchemaVersion,
// but hosts did not ship every omission at the schema that introduced it. CPA
// v8.0.44-v8.0.46 report schema 7 and omit only request interceptor bodies;
// frontend authentication omission arrived in v8.0.47, which reports schema 8.
// Observer declares only what the host understands.
const (
	bodyOmitSchemaVersion = max(pluginabi.SchemaVersionFrontendAuthOmitBody, pluginabi.SchemaVersionRequestInterceptorOmitBody)
	// interceptorOmitHostSchema is the first host schema that omits request
	// interceptor bodies on request.
	interceptorOmitHostSchema = pluginabi.SchemaVersionRequestInterceptorOmitBody
	// frontendAuthOmitHostSchema is the first host schema that omits frontend
	// authentication bodies on request. The SDK constant for it is the schema a
	// plugin must register, not the first host that implements it.
	frontendAuthOmitHostSchema = 8
)

// registrationResponse declares the capabilities for one host. Hosts below
// interceptorOmitHostSchema keep the original schema 6 declaration and receive
// every body, so Observer stays compatible with them.
func registrationResponse(hostSchema uint32, inspectBody bool) registration {
	// FrontendAuthProviderExclusive is intentionally absent: native CPA Keys and
	// other plugins must stay in the host authentication chain.
	caps := map[string]bool{"frontend_auth_provider": true, "request_interceptor": true, "request_lifecycle_plugin": true, "usage_plugin": true, "management_api": true}
	if hostSchema < interceptorOmitHostSchema {
		return registration{6, Metadata(), caps}
	}
	// The after-auth hook does nothing, and authentication reads headers and
	// query only, so the host must not read, encode and copy the body for them.
	// The before-auth hook still gets it while body inspection is on.
	caps["request_interceptor_omit_body_after"] = true
	if !inspectBody {
		caps["request_interceptor_omit_body_before"] = true
	}
	if hostSchema >= frontendAuthOmitHostSchema {
		caps["frontend_auth_provider_omit_body"] = true
	}
	return registration{bodyOmitSchemaVersion, Metadata(), caps}
}
