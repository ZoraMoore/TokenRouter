package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
)

const revivetokenTestAccountID = "a123456789abcdef0123456789abcdef"

// TestReviveTokenFindsTwelveIndependentWorkspaces returns all memberships for
// one email even when filters were supplied. Discovery must send the selected
// binding filters and locally choose its exact workspace and user identity.
func TestReviveTokenFindsTwelveIndependentWorkspaces(t *testing.T) {
	var archives []providercore.ReviveAccount
	for i := int64(1); i <= 12; i++ {
		archives = append(archives, providercore.ReviveAccount{
			ID: fmt.Sprintf("%032x", i), Email: "acct@example.org", ProviderID: &i,
			WorkspaceID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i), ChatGPTUserID: "user-a",
		})
	}
	var expected providercore.ReviveAccountIdentity
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, expected.Email, r.URL.Query().Get("email"))
		require.Equal(t, fmt.Sprint(expected.ProviderID), r.URL.Query().Get("provider_id"))
		require.Equal(t, expected.WorkspaceID, r.URL.Query().Get("workspace_id"))
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"total": len(archives), "items": archives}))
	}))
	defer srv.Close()
	client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture-secret", http: srv.Client()}
	for _, archive := range archives {
		expected = providercore.ReviveAccountIdentity{Email: archive.Email, ProviderID: *archive.ProviderID,
			WorkspaceID: archive.WorkspaceID, ChatGPTUserID: archive.ChatGPTUserID}
		id, err := client.FindAccount(t.Context(), expected)
		require.NoError(t, err)
		require.Equal(t, archive.ID, id)
	}
}

// TestReviveTokenRejectsAmbiguousOrChangedIdentity exercises duplicate
// bindings, partial workspace IDs, missing users, and changing archive identity.
// Every rejected lookup must finish before a pool mutation can be submitted.
func TestReviveTokenRejectsAmbiguousOrChangedIdentity(t *testing.T) {
	for _, scenario := range []string{"duplicate binding", "wrong provider", "workspace prefix", "wrong user", "missing user", "identity changes across pages", "email changes across pages", "total changes across pages"} {
		t.Run(scenario, func(t *testing.T) {
			providerID := int64(7)
			archive := providercore.ReviveAccount{ID: revivetokenTestAccountID, Email: "acct@example.org", ProviderID: &providerID,
				WorkspaceID: "00000000-0000-4000-8000-000000000007", ChatGPTUserID: "user-a"}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, http.MethodGet, r.Method)
				item := archive
				total := 1
				switch scenario {
				case "wrong provider":
					other := int64(8)
					item.ProviderID = &other
				case "workspace prefix":
					item.WorkspaceID = "00000000"
				case "wrong user":
					item.ChatGPTUserID = "user-b"
				case "missing user":
					item.ChatGPTUserID = ""
				case "identity changes across pages":
					total = 101
					if r.URL.Query().Get("page") == "2" {
						item.WorkspaceID = "00000000-0000-4000-8000-000000000008"
					}
				case "email changes across pages":
					total = 101
					if r.URL.Query().Get("page") == "2" {
						item.Email = "another@example.org"
					}
				case "total changes across pages":
					total = 101
					if r.URL.Query().Get("page") == "2" {
						total = 102
					}
				}
				items := []providercore.ReviveAccount{item}
				if scenario == "duplicate binding" {
					item.ID = "b123456789abcdef0123456789abcdef"
					items = append(items, item)
					total = 2
				}
				require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"total": total, "items": items}))
			}))
			defer srv.Close()
			client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture-secret", http: srv.Client()}
			id, err := client.FindAccount(t.Context(), providercore.ReviveAccountIdentity{
				Email: archive.Email, ProviderID: providerID, WorkspaceID: archive.WorkspaceID, ChatGPTUserID: archive.ChatGPTUserID})
			require.Error(t, err)
			require.Empty(t, id)
		})
	}
}

// TestReviveTokenRejectsIncompleteLookup sends identities missing one required
// field. Validation must reject each input before making an HTTP request or
// transmitting the configured service credential.
func TestReviveTokenRejectsIncompleteLookup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid identity reached archive HTTP discovery")
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer srv.Close()
	client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture-secret", http: srv.Client()}
	for _, identity := range []providercore.ReviveAccountIdentity{
		{Email: "acct@example.org", WorkspaceID: "workspace", ChatGPTUserID: "user"},
		{Email: "acct@example.org", ProviderID: 7, ChatGPTUserID: "user"},
		{Email: "acct@example.org", ProviderID: 7, WorkspaceID: "workspace"},
		{Email: "not-an-email", ProviderID: 7, WorkspaceID: "workspace", ChatGPTUserID: "user"},
	} {
		id, err := client.FindAccount(t.Context(), identity)
		require.ErrorContains(t, err, "身份")
		require.Empty(t, id)
	}
}

// TestReviveTokenOtherWorkspaceChangesDoNotReplaceSelectedIdentity changes an
// unrelated workspace between result pages. Its identity is independent of the
// selected archive and must leave that archive's complete binding match intact.
func TestReviveTokenOtherWorkspaceChangesDoNotReplaceSelectedIdentity(t *testing.T) {
	providerID, otherID := int64(7), int64(8)
	wanted := providercore.ReviveAccount{ID: revivetokenTestAccountID, Email: "acct@example.org", ProviderID: &providerID,
		WorkspaceID: "workspace-a", ChatGPTUserID: "user-a"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other := providercore.ReviveAccount{ID: "b123456789abcdef0123456789abcdef", Email: wanted.Email, ProviderID: &otherID,
			WorkspaceID: "workspace-b", ChatGPTUserID: "user-a"}
		if r.URL.Query().Get("page") == "2" {
			other.WorkspaceID = "workspace-c"
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"total": 101, "items": []providercore.ReviveAccount{other, wanted}}))
	}))
	defer srv.Close()
	client := &ReviveClient{baseURL: srv.URL, apiKey: "fixture-secret", http: srv.Client()}
	id, err := client.FindAccount(t.Context(), providercore.ReviveAccountIdentity{
		Email: wanted.Email, ProviderID: providerID, WorkspaceID: wanted.WorkspaceID, ChatGPTUserID: wanted.ChatGPTUserID})
	require.NoError(t, err)
	require.Equal(t, wanted.ID, id)
}

// TestReviveTokenFindsUniqueExactBindingAcrossPages repeats one matching archive
// on two result pages beside an unrelated email. Stable repeated rows must
// resolve to one complete binding rather than create a duplicate error.
func TestReviveTokenFindsUniqueExactBindingAcrossPages(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" || r.URL.Query().Get("email") != "user+2@example.org" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("page") {
		case "1":
			_, _ = io.WriteString(w, `{"data":{"total":101,"items":[{"account_id":"`+revivetokenTestAccountID+`","email":"USER+2@EXAMPLE.ORG","provider_id":7,"workspace_id":"workspace","chatgpt_user_id":"user"}]}}`)
		case "2":
			_, _ = io.WriteString(w, `{"total":101,"items":[{"account_id":"`+revivetokenTestAccountID+`","email":"user+2@example.org","provider_id":7,"workspace_id":"workspace","chatgpt_user_id":"user"},{"account_id":"b123456789abcdef0123456789abcdef","email":"anotheruser+2@example.org"}]}`)
		default:
			http.Error(w, "bad page", http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	client := &ReviveClient{baseURL: srv.URL, apiKey: "test-secret", http: srv.Client()}
	id, err := client.FindAccount(ctx, providercore.ReviveAccountIdentity{Email: "user+2@example.org", ProviderID: 7, WorkspaceID: "workspace", ChatGPTUserID: "user"})
	require.NoError(t, err)
	require.Equal(t, revivetokenTestAccountID, id)
}

func TestReviveTokenMutationRequires202AndDoesNotReturnRemoteBody(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 || r.Header.Get("Idempotency-Key") != "fixture-delete" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/pool-account") && r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"operation_id":"d123456789abcdef0123456789abcdef"}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"message":"database-private-value"}`)
	}))
	defer srv.Close()
	client := &ReviveClient{baseURL: srv.URL, apiKey: "test-secret", http: srv.Client()}
	id, err := client.DeletePoolAccount(ctx, revivetokenTestAccountID, "fixture-delete")
	require.NoError(t, err)
	require.Equal(t, "d123456789abcdef0123456789abcdef", id)
	_, err = client.SyncAccount(ctx, revivetokenTestAccountID, "fixture-delete")
	require.ErrorContains(t, err, "403")
	require.NotContains(t, err.Error(), "database-private-value")
}
