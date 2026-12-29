//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestManagedProviderAccountGuards(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "http://bridge:8080/v1", "api_key": "secret"}, Extra: ManagedProviderExtra("accio")}
	input := &CreateAccountInput{Platform: account.Platform, Type: account.Type, Extra: account.Extra}
	require.Error(t, validateManagedProviderCreate(input))
	input.ManagedProvider = "accio"
	require.NoError(t, validateManagedProviderCreate(input))
	proxy := int64(1)
	for _, update := range []*UpdateAccountInput{
		{Type: AccountTypeOAuth}, {ProxyID: &proxy},
		{Credentials: map[string]any{"base_url": "https://changed.invalid"}},
		{Credentials: map[string]any{"api_key": "other"}},
		{Extra: map[string]any{"openai_responses_mode": "force_responses"}},
		{Extra: map[string]any{"managed_provider": "workbuddy"}},
	} {
		require.Error(t, guardManagedProviderUpdate(account, update))
	}
	update := &UpdateAccountInput{Name: "new name", Credentials: map[string]any{"model_mapping": map[string]any{"m": "m"}}, Extra: map[string]any{"quota_limit": 10}}
	require.NoError(t, guardManagedProviderUpdate(account, update))
	require.Equal(t, "accio", update.Extra["managed_provider"])
	require.Equal(t, "force_chat_completions", update.Extra["openai_responses_mode"])
	require.Equal(t, "http://bridge:8080/v1", update.Credentials["base_url"])
	require.Equal(t, "secret", MergePreservingSensitiveCreds(account.Credentials, update.Credentials)["api_key"])
	require.NoError(t, guardManagedProviderUpdate(&Account{}, &UpdateAccountInput{Credentials: map[string]any{"base_url": "https://new.example.org"}}))
}
