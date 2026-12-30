//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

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

type managedPoolRepo struct {
	AccountRepository
	rows []Account
}

func (r *managedPoolRepo) ListAllWithFilters(context.Context, string, string, string, string, int64, string) ([]Account, error) {
	return r.rows, nil
}
func TestManagedProviderPool(t *testing.T) {
	repo := &managedPoolRepo{rows: []Account{{Extra: ManagedProviderExtra("workbuddy"), Credentials: map[string]any{"api_key": "pool"}, Status: "disabled"}}}
	s := &adminServiceImpl{accountRepo: repo}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, key := range []string{"pool", "other"} {
		used, err := s.managedKeyInUse(ctx, "workbuddy", key)
		require.NoError(t, err)
		require.Equal(t, key == "pool", used)
	}
}

func (r *managedPoolRepo) CreateWithAccountGroups(_ context.Context, a *Account, groups []AccountGroup) error {
	if len(groups) != 1 || groups[0].GroupID != 9 || groups[0].Priority != 1 {
		return errors.New("unexpected groups")
	}
	r.rows = append(r.rows, *a)
	return nil
}
func TestManagedProviderCreatePoolOnce(t *testing.T) {
	repo := &managedPoolRepo{}
	s := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo}
	input := &CreateAccountInput{Name: "test", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, ManagedProvider: "workbuddy", Extra: ManagedProviderExtra("workbuddy"), Credentials: map[string]any{"base_url": "http://bridge/v1", "api_key": "pool"}, GroupIDs: []int64{9}, SkipMixedChannelCheck: true}
	_, err := s.CreateAccount(context.Background(), input)
	require.NoError(t, err)
	_, err = s.CreateAccount(context.Background(), input)
	require.ErrorContains(t, err, "WORKBUDDY_POOL_ALREADY_BOUND")
	require.Len(t, repo.rows, 1)
}

func TestManagedProviderDirectDuplicate(t *testing.T) {
	repo := &managedPoolRepo{}
	s := &adminServiceImpl{accountRepo: repo, accountDuplicateRepo: repo}
	input := &CreateAccountInput{Name: "test", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, ManagedProvider: "workbuddy", Extra: ManagedProviderExtra("workbuddy"), Credentials: map[string]any{"base_url": "http://bridge/v1", "api_key": "first", "managed_identity": "same-user"}, GroupIDs: []int64{9}, SkipMixedChannelCheck: true}
	_, err := s.CreateAccount(context.Background(), input)
	require.NoError(t, err)
	input.Credentials = map[string]any{"base_url": "http://bridge/v1", "api_key": "second", "managed_identity": "same-user"}
	_, err = s.CreateAccount(context.Background(), input)
	require.ErrorContains(t, err, "WORKBUDDY_ALREADY_BOUND")
	require.Len(t, repo.rows, 1)
}
