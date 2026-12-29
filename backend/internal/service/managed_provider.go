package service

import (
	"maps"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
)

const managedProviderKey = "managed_provider"

var errManagedProviderImmutable = infraerrors.BadRequest("MANAGED_PROVIDER_BINDING_IMMUTABLE", "Managed provider routing and credentials are fixed by authorization; add a new account to change the binding")

// ManagedProviderExtra is deliberately small: the regular OpenAI scheduler
// handles accounting, grouping and the Chat Completions protocol bridge.
func ManagedProviderExtra(provider string) map[string]any {
	return map[string]any{
		managedProviderKey:                  provider,
		openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions),
	}
}

func isManagedProviderAccount(a *Account) bool {
	if a == nil || !a.IsOpenAIApiKey() {
		return false
	}
	p, _ := a.Extra[managedProviderKey].(string)
	return p == "accio" || p == "workbuddy"
}

func validateManagedProviderCreate(input *CreateAccountInput) error {
	_, marked := input.Extra[managedProviderKey]
	if !marked && input.ManagedProvider == "" {
		return nil
	}
	if (input.ManagedProvider != "accio" && input.ManagedProvider != "workbuddy") || input.Platform != PlatformOpenAI || input.Type != AccountTypeAPIKey || input.ProxyID != nil || input.Extra[managedProviderKey] != input.ManagedProvider {
		return errManagedProviderImmutable
	}
	input.Extra = ManagedProviderExtra(input.ManagedProvider)
	return nil
}

func touchesManagedRouting(extra map[string]any) bool {
	for _, key := range []string{openai_compat.ExtraKeyResponsesMode, openai_compat.ExtraKeyResponsesSupported, "openai_passthrough", "openai_apikey_responses_websockets_v2_mode", "openai_apikey_responses_websockets_v2_enabled", "custom_base_url", "custom_base_url_enabled", "openai_endpoint_capabilities"} {
		if _, ok := extra[key]; ok {
			return true
		}
	}
	return false
}

func guardManagedProviderUpdate(account *Account, input *UpdateAccountInput) error {
	if !isManagedProviderAccount(account) {
		if _, marked := input.Extra[managedProviderKey]; marked {
			return errManagedProviderImmutable
		}
		return nil
	}
	if input.ProxyID != nil || (input.Type != "" && input.Type != account.Type) || input.ProbeEnabled != nil || input.GroupSyncEnabled != nil || input.RateSyncEnabled != nil || touchesManagedRouting(input.Extra) {
		return errManagedProviderImmutable
	}
	if input.Extra != nil {
		if p, ok := input.Extra[managedProviderKey]; ok && p != account.Extra[managedProviderKey] {
			return errManagedProviderImmutable
		}
		provider, _ := account.Extra[managedProviderKey].(string) // validated by isManagedProviderAccount
		maps.Copy(input.Extra, ManagedProviderExtra(provider))
	}
	if len(input.Credentials) > 0 {
		if _, ok := input.Credentials["model_mapping"]; !ok || len(input.Credentials) != 1 {
			return errManagedProviderImmutable
		}
		// Native updates replace all non-secret fields, so restore the pinned
		// bridge base URL rather than letting an omitted URL select OpenAI.
		input.Credentials["base_url"] = account.GetCredential("base_url")
		input.Credentials[openAIEndpointCapabilitiesCredentialKey] = []string{string(OpenAIEndpointCapabilityChatCompletions)}
	}
	return nil
}
