package service

import (
	"context"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/managedbridge"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
)

const managedProviderKey = "managed_provider"

// The fork Compose deployment runs a single application process.
var workBuddyCreateMu sync.Mutex

func (s *adminServiceImpl) managedKeyInUse(ctx context.Context, provider, key string) (bool, error) {
	return s.managedCredentialInUse(ctx, provider, "api_key", key)
}
func (s *adminServiceImpl) managedCredentialInUse(ctx context.Context, provider, field, key string) (bool, error) {
	accounts, err := s.accountRepo.ListAllWithFilters(ctx, PlatformOpenAI, AccountTypeAPIKey, "", "", 0, "")
	if err != nil {
		return false, err
	}
	for i := range accounts {
		if accounts[i].Extra[managedProviderKey] == provider && accounts[i].GetCredential(field) == key {
			return true, nil
		}
	}
	return false, nil
}

func localGrantBinding(a *Account) string {
	if a != nil && a.Extra[managedProviderKey] == "workbuddy" && strings.HasSuffix(a.GetCredential("base_url"), "/api/v1/internal/managed/workbuddy/v1") && strings.HasPrefix(a.GetCredential("api_key"), "wbd_") {
		return a.GetCredential("api_key")
	}
	if a == nil || a.Extra[managedProviderKey] != "accio" || !strings.HasSuffix(a.GetCredential("base_url"), "/api/v1/internal/managed/accio/v1") {
		return ""
	}
	return a.GetCredential("api_key")
}

// Delay past the maximum authorization lifetime so a failed save can be retried.
func (s *adminServiceImpl) scheduleGrantCleanup(key string, delay time.Duration) {
	if key == "" {
		return
	}
	time.AfterFunc(delay, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		provider, raw := "accio", key
		if strings.HasPrefix(key, "wbd_") && len(key) == 47 {
			provider, raw = "workbuddy", key[4:]
		}
		used, err := s.managedKeyInUse(ctx, provider, key)
		if used {
			return
		}
		if err == nil {
			dir := os.Getenv("DATA_DIR")
			if dir == "" {
				dir = "/app/data"
			}
			err = managedbridge.RemoveManagedGrant(filepath.Join(dir, "managed-"+provider), raw)
		}
		if err != nil {
			slog.Warn("Managed grant cleanup skipped; check account database and grant locks")
		}
	})
}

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
		if id := account.GetCredential("managed_identity"); id != "" {
			input.Credentials["managed_identity"] = id
		}
		input.Credentials[openAIEndpointCapabilitiesCredentialKey] = []string{string(OpenAIEndpointCapabilityChatCompletions)}
	}
	return nil
}

func hasLocalManagedSetup() bool {
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		dir = "/app/data"
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	for _, provider := range []string{"accio", "workbuddy"} {
		if _, err := root.Stat("managed-" + provider + "-settings.enc"); err == nil {
			return true
		}
	}
	return false
}
